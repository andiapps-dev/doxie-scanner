package storage

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Store persists scan jobs under a single root directory. Every method
// is a thin, direct filesystem operation — no caching, no database — by
// design, since this is meant to be trivially inspectable and robust
// rather than fast at a scale this tool will never see.
type Store struct {
	root string
}

// New returns a Store rooted at root. It does not create or validate the
// directory — call CheckWritable for that (main.go does this once at
// startup, since the data directory is a hard requirement, not an
// optional cache).
func New(root string) *Store {
	return &Store{root: root}
}

// Root returns the store's root directory.
func (s *Store) Root() string { return s.root }

// ErrInvalidID is returned for a job id that isn't a single plain folder
// name. Ids reach the store from request bodies and URLs, and each one is
// joined into a filesystem path, so one with a separator or ".." in it
// must never get that far.
var ErrInvalidID = errors.New("storage: invalid job id")

func validJobID(id string) bool { return plainName(id) }

// ErrInvalidName is returned for a page file name that isn't a single plain
// file name. Page file names come from a job's stored metadata today, but
// each one is joined into a filesystem path, so the store refuses any with
// a separator or ".." in it rather than relying on every caller to have
// checked.
var ErrInvalidName = errors.New("storage: invalid file name")

// plainName reports whether name is one plain path element: not empty, not
// ".", local to the folder it is joined to, and with no separator or NUL byte
// in it. filepath.IsLocal is what refuses "..", and is also the form of check
// the code scanner recognises.
func plainName(name string) bool {
	return filepath.IsLocal(name) && name != "." && !strings.ContainsAny(name, "/\\\x00")
}

// pagePath is the path of one page file of a job. It refuses an id or a
// name that isn't a plain path element, and keeps only the final element
// of each, so the result is always inside that job's pages folder.
func (s *Store) pagePath(jobID, filename string) (string, error) {
	if !validJobID(jobID) {
		return "", ErrInvalidID
	}
	if !plainName(filename) {
		return "", ErrInvalidName
	}
	return filepath.Join(s.pagesDir(jobID), filepath.Base(filename)), nil
}

func (s *Store) jobsDir() string { return filepath.Join(s.root, "jobs") }

// jobDir is the folder of one job. Callers check the id with validJobID
// first; filepath.Base keeps only its last element as a second guard, so a
// job folder can never resolve outside the jobs folder.
func (s *Store) jobDir(id string) string { return filepath.Join(s.jobsDir(), filepath.Base(id)) }
func (s *Store) pagesDir(id string) string {
	return filepath.Join(s.jobDir(id), "pages")
}
func (s *Store) metaPath(id string) string {
	return filepath.Join(s.jobDir(id), "meta.json")
}

// CheckWritable verifies the store's root directory exists and is
// writable, creating it if necessary. This is the mechanism behind the
// "data directory is required" guarantee: main.go calls this once at
// startup and refuses to serve requests if it fails, since a silently
// unwritable data directory is exactly how scans get lost.
func (s *Store) CheckWritable() error {
	if err := os.MkdirAll(s.root, 0o755); err != nil {
		return fmt.Errorf("data directory %q is not usable: %w", s.root, err)
	}
	probe := filepath.Join(s.root, ".write-test")
	if err := os.WriteFile(probe, []byte("ok"), 0o644); err != nil {
		return fmt.Errorf("data directory %q is not writable: %w", s.root, err)
	}
	return os.Remove(probe)
}

// CreateJob creates the on-disk directory structure for a new job and
// writes its initial metadata.
func (s *Store) CreateJob(meta JobMeta) error {
	if !validJobID(meta.ID) {
		return ErrInvalidID
	}
	if err := os.MkdirAll(s.pagesDir(meta.ID), 0o755); err != nil {
		return fmt.Errorf("storage: create job %q: %w", meta.ID, err)
	}
	return s.SaveMeta(meta)
}

// SaveMeta writes (or overwrites) a job's meta.json.
func (s *Store) SaveMeta(meta JobMeta) error {
	if !validJobID(meta.ID) {
		return ErrInvalidID
	}
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return fmt.Errorf("storage: marshal metadata for job %q: %w", meta.ID, err)
	}
	if err := os.WriteFile(s.metaPath(meta.ID), data, 0o644); err != nil {
		return fmt.Errorf("storage: write metadata for job %q: %w", meta.ID, err)
	}
	return nil
}

// LoadMeta reads a job's meta.json.
func (s *Store) LoadMeta(id string) (JobMeta, error) {
	if !validJobID(id) {
		return JobMeta{}, ErrInvalidID
	}
	data, err := os.ReadFile(s.metaPath(id))
	if err != nil {
		return JobMeta{}, fmt.Errorf("storage: read metadata for job %q: %w", id, err)
	}
	var meta JobMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return JobMeta{}, fmt.Errorf("storage: parse metadata for job %q: %w", id, err)
	}
	return meta, nil
}

// ListJobs returns every job's metadata, newest first. Job directories
// that exist but whose metadata can't be read (e.g. a partially-written
// job from a crash mid-scan) are silently skipped rather than failing
// the whole listing.
func (s *Store) ListJobs() ([]JobMeta, error) {
	entries, err := os.ReadDir(s.jobsDir())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("storage: list jobs: %w", err)
	}

	jobs := make([]JobMeta, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		meta, err := s.LoadMeta(e.Name())
		if err != nil {
			continue
		}
		jobs = append(jobs, meta)
	}
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].CreatedAt.After(jobs[j].CreatedAt) })
	return jobs, nil
}

// SavePageFile writes one page image file (front or back) for a job.
func (s *Store) SavePageFile(jobID, filename string, data []byte) error {
	path, err := s.pagePath(jobID, filename)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("storage: write page file %q for job %q: %w", filename, jobID, err)
	}
	return nil
}

// LoadPageFile reads one page image file for a job.
func (s *Store) LoadPageFile(jobID, filename string) ([]byte, error) {
	path, err := s.pagePath(jobID, filename)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("storage: read page file %q for job %q: %w", filename, jobID, err)
	}
	return data, nil
}

// PageFilePath returns the absolute on-disk path of one page image file
// for a job, for callers that need to hand a real path to an external
// tool (e.g. internal/ocr, which shells out to unpaper/tesseract)
// instead of reading the file's bytes into memory themselves. It returns
// ErrInvalidID or ErrInvalidName rather than a path that could point
// outside the job's pages folder.
func (s *Store) PageFilePath(jobID, filename string) (string, error) {
	return s.pagePath(jobID, filename)
}

// RenamePageFile renames a page image file within a job (e.g. when pages
// are renumbered after a deletion). A cheap metadata-only operation
// since it never touches the file's contents.
func (s *Store) RenamePageFile(jobID, oldFilename, newFilename string) error {
	oldPath, err := s.pagePath(jobID, oldFilename)
	if err != nil {
		return err
	}
	newPath, err := s.pagePath(jobID, newFilename)
	if err != nil {
		return err
	}
	if err := os.Rename(oldPath, newPath); err != nil {
		return fmt.Errorf("storage: rename page file %q to %q for job %q: %w", oldFilename, newFilename, jobID, err)
	}
	return nil
}

// DeletePageFile removes one page image file for a job.
func (s *Store) DeletePageFile(jobID, filename string) error {
	path, err := s.pagePath(jobID, filename)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("storage: delete page file %q for job %q: %w", filename, jobID, err)
	}
	return nil
}

func (s *Store) thumbsDir(id string) string { return filepath.Join(s.jobDir(id), "thumbs") }

// LoadThumb reads a cached thumbnail by name, or reports it missing.
func (s *Store) LoadThumb(jobID, name string) ([]byte, error) {
	if !validJobID(jobID) {
		return nil, ErrInvalidID
	}
	return os.ReadFile(filepath.Join(s.thumbsDir(jobID), filepath.Base(name)))
}

// SaveThumb caches a thumbnail under name, and removes any other cached
// thumbnail whose name starts with prefix (the older versions of the same
// page, which can't be asked for again).
func (s *Store) SaveThumb(jobID, name, prefix string, data []byte) error {
	if !validJobID(jobID) {
		return ErrInvalidID
	}
	dir := s.thumbsDir(jobID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("storage: create thumbnail folder for job %q: %w", jobID, err)
	}
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if e.Name() != name && strings.HasPrefix(e.Name(), prefix) {
				_ = os.Remove(filepath.Join(dir, e.Name()))
			}
		}
	}
	if err := os.WriteFile(filepath.Join(dir, filepath.Base(name)), data, 0o644); err != nil {
		return fmt.Errorf("storage: write thumbnail for job %q: %w", jobID, err)
	}
	return nil
}

// ClearThumbs drops every cached thumbnail of a job. They are only a
// cache: the next request makes them again. Used when pages are
// renumbered, so a thumbnail can't be left under a file name that now
// holds a different page.
func (s *Store) ClearThumbs(jobID string) error {
	if !validJobID(jobID) {
		return ErrInvalidID
	}
	return os.RemoveAll(s.thumbsDir(jobID))
}

// DeleteJob removes a job's entire directory (metadata and all pages).
func (s *Store) DeleteJob(id string) error {
	if !validJobID(id) {
		return ErrInvalidID
	}
	if err := os.RemoveAll(s.jobDir(id)); err != nil {
		return fmt.Errorf("storage: delete job %q: %w", id, err)
	}
	return nil
}
