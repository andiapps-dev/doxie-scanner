package doxiedx400

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/jpeg"
	"sync"
	"time"

	"github.com/andiapps-dev/doxie-scanner/internal/driver"
	"github.com/andiapps-dev/doxie-scanner/internal/scsiusb"
	"github.com/disintegration/imaging"
)

const defaultResolution = 300

func init() {
	driver.Register("doxie-dx400", New)
}

// New constructs a Doxie Pro DX400 driver.Driver.
func New() driver.Driver { return &dxDriver{} }

// dxDriver is shared by the status badge, scans and the button watcher,
// which all need the one USB interface, so mu says who has it.
type dxDriver struct {
	mu       sync.Mutex
	watching scsiusb.BulkDevice // held by the button watcher; nil when it isn't
	sessions int                // scan sessions currently open
}

func (d *dxDriver) Info() driver.Info {
	return driver.Info{
		Name:   "doxie-dx400",
		Vendor: "Avision (Doxie)",
		Model:  "Doxie Pro DX400",
		VID:    VID,
		PID:    PID,
	}
}

// openDeviceFunc is swapped out by tests for a fake device.
var openDeviceFunc = func() (scsiusb.BulkDevice, error) {
	return scsiusb.Open(VID, PID, usbInterfaceNum, epBulkIn&0x0f, epBulkOut&0x0f, epInterrupt&0x0f)
}

// Detect reports whether the scanner can be opened right now. There is no
// cheaper probe than opening it, unless the button watcher already has it
// open, which answers the question by itself.
func (d *dxDriver) Detect(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.watching != nil {
		return nil
	}
	dev, err := openDeviceFunc()
	if err != nil {
		return err
	}
	return dev.Close()
}

func (d *dxDriver) Open(ctx context.Context) (driver.Session, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stopWatchingLocked()
	dev, err := openDeviceFunc()
	if err != nil {
		return nil, err
	}
	d.sessions++
	return &session{dev: dev, sleep: time.Sleep, release: sync.OnceFunc(d.sessionClosed)}, nil
}

func (d *dxDriver) sessionClosed() {
	d.mu.Lock()
	d.sessions--
	d.mu.Unlock()
}

func (d *dxDriver) stopWatchingLocked() {
	if d.watching != nil {
		_ = d.watching.Close()
		d.watching = nil
	}
}

// How long the watcher waits for a press before letting go of the scanner
// for a moment (so a scan or a status check never waits longer than this),
// and how long it rests when the scanner can't be had.
const (
	buttonSlice = 250 * time.Millisecond
	buttonRetry = 2 * time.Second
)

// WatchButton calls onPress for each press of the scanner's own button. It
// holds the scanner open between scans, and lets go the moment Open needs it
// (a scan, from the page or from the button itself); it takes it back when
// the scan's session closes. A scanner that isn't plugged in is simply
// retried.
func (d *dxDriver) WatchButton(ctx context.Context, onPress func()) {
	defer func() {
		d.mu.Lock()
		d.stopWatchingLocked()
		d.mu.Unlock()
	}()
	for ctx.Err() == nil {
		pressed, ok := d.pollButton(ctx)
		switch {
		case pressed:
			onPress()
		case !ok:
			select {
			case <-ctx.Done():
			case <-time.After(buttonRetry):
			}
		}
	}
}

// pollButton listens for one slice. ok is false when the scanner couldn't
// be listened to at all (busy with a scan, unplugged, no interrupt pipe).
func (d *dxDriver) pollButton(ctx context.Context) (pressed, ok bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.sessions > 0 {
		return false, false
	}
	if d.watching == nil {
		dev, err := openDeviceFunc()
		if err != nil {
			return false, false
		}
		if _, ok := dev.(scsiusb.InterruptReader); !ok {
			_ = dev.Close() // nothing to listen on
			return false, false
		}
		d.watching = dev
	}
	pressed, err := (&session{dev: d.watching}).WaitForButton(ctx, buttonSlice)
	if err != nil {
		d.stopWatchingLocked() // unplugged mid-wait, most likely
		return false, false
	}
	return pressed, true
}

// Within a stack, the next sheet can take a moment to reach the paper
// sensor after the last one leaves.
const (
	nextSheetWait = time.Second
	nextSheetPoll = 100 * time.Millisecond
)

// session follows Doxie's driver, which keeps the scan job reserved for a
// whole stack and only releases the scan unit between sheets. Releasing
// the job after every sheet left the next sheet half fed.
type session struct {
	dev   scsiusb.BulkDevice
	batch *window // the open stack's settings; nil between stacks
	sleep func(time.Duration)
	// release tells the driver this session is done with the scanner, so the
	// button watcher may take it back. Nil for a session built without one.
	release func()
}

// HasNextPage reports whether paper is waiting. Inside a stack, "no
// paper" only counts once it has lasted nextSheetWait.
func (s *session) HasNextPage(ctx context.Context) (bool, error) {
	paper, err := hasPaper(s.dev)
	for waited := time.Duration(0); err == nil && !paper && s.batch != nil && waited < nextSheetWait; waited += nextSheetPoll {
		s.sleep(nextSheetPoll)
		paper, err = hasPaper(s.dev)
	}
	return paper, err
}

// side is one side of a sheet exactly as the scanner delivered it.
type side struct {
	JPEG []byte // a complete JPEG file
	// XDPI and YDPI are the sampling resolution. They differ when the
	// scanner reads fewer lines per inch than columns (200 dpi is read at
	// 300 across), so the pixels must be squared up before use.
	XDPI, YDPI int
}

// sheet is what one trip of a sheet through the scanner yields.
type sheet struct {
	Front side
	Back  *side // nil only for a simplex scan
}

// scanSides scans the next sheet and returns each side as the scanner's
// own JPEG.
func (s *session) scanSides(ctx context.Context, opts driver.ScanOptions) (sheet, error) {
	res := opts.Resolution
	if res == 0 {
		res = defaultResolution
	}
	w, err := newWindow(res, opts.Duplex)
	if err != nil {
		return sheet{}, err
	}
	sides, err := s.scanSheet(w, quantTables[res])
	if err != nil {
		_ = s.EndBatch(ctx) // the scan error is what the person needs to see
		return sheet{}, err
	}

	mk := func(jpg []byte) side { return side{JPEG: jpg, XDPI: w.xRes, YDPI: w.yRes} }
	out := sheet{Front: mk(sides[0])}
	if opts.Duplex {
		back := mk(sides[1])
		out.Back = &back
	}
	return out, nil
}

// ScanPage scans the next sheet and decodes each side. A duplex back with
// nothing printed on it is reported as BackBlank instead of being returned.
func (s *session) ScanPage(ctx context.Context, opts driver.ScanOptions) (driver.Page, error) {
	sh, err := s.scanSides(ctx, opts)
	if err != nil {
		return driver.Page{}, err
	}
	front, err := decode(sh.Front)
	if err != nil {
		return driver.Page{}, fmt.Errorf("doxiedx400: front side: %w", err)
	}
	page := driver.Page{Front: front}
	if sh.Back == nil {
		return page, nil
	}
	back, err := decode(*sh.Back)
	if err != nil {
		return driver.Page{}, fmt.Errorf("doxiedx400: back side: %w", err)
	}
	if isBlank(back) {
		page.BackBlank = true
	} else {
		page.Back = back
	}
	return page, nil
}

// decode turns a side's JPEG into square pixels.
func decode(sd side) (*image.NRGBA, error) {
	img, err := jpeg.Decode(bytes.NewReader(sd.JPEG))
	if err != nil {
		return nil, err
	}
	out := image.NewNRGBA(img.Bounds())
	draw.Draw(out, out.Bounds(), img, img.Bounds().Min, draw.Src)
	if sd.XDPI != sd.YDPI && sd.XDPI > 0 && sd.YDPI > 0 {
		// 200 dpi is read at 300 across: shrink the width to match the
		// lines, so a pixel is as wide as it is tall.
		b := out.Bounds()
		return imaging.Resize(out, b.Dx()*sd.YDPI/sd.XDPI, b.Dy(), imaging.Lanczos), nil
	}
	return out, nil
}

// A back is blank only when both of these hold: little of the whole side is
// darker than paper, and no half-inch square of it has print. The first
// alone threw away real content: a few lines of text or a signature darken
// far less than 2% of a page (8 lines of 11 pt is 1.5%). A dropped back is
// not saved, so both lean towards keeping a side. Genuine blank backs
// (show-through and shading) measure well under both.
const (
	blankDarkThreshold        = 180
	blankInkFractionThreshold = 0.02
	blankSquareThreshold      = 0.03

	scanWidthInches = 8.5 // the DX400 always reads this much across
	inkCellInches   = 0.25
	// Left out of the square search, where the scanner's start line and the
	// shadows along the sheet's edges would pass for print.
	inkMarginInches = 0.25
)

func isBlank(img *image.NRGBA) bool {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	if w*h == 0 {
		return true
	}
	dark := 0
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if isDark(img, x, y) {
				dark++
			}
		}
	}
	return float64(dark)/float64(w*h) < blankInkFractionThreshold &&
		densestSquare(img) < blankSquareThreshold
}

func isDark(img *image.NRGBA, x, y int) bool {
	o := y*img.Stride + x*4
	return int(img.Pix[o])+int(img.Pix[o+1])+int(img.Pix[o+2]) < 3*blankDarkThreshold
}

// densestSquare is the dark share of the most printed half-inch square inside
// the margin. The square is two by two cells and slides a cell at a time, so
// print straddling a cell boundary still falls inside one. A scan too small to
// hold a square reports 0 and is judged on the whole side alone.
func densestSquare(img *image.NRGBA) float64 {
	inch := float64(img.Bounds().Dx()) / scanWidthInches
	cell, margin := int(inkCellInches*inch), int(inkMarginInches*inch)
	if cell < 1 {
		return 0
	}
	cols := (img.Bounds().Dx() - 2*margin) / cell
	rows := (img.Bounds().Dy() - 2*margin) / cell
	if cols < 2 || rows < 2 {
		return 0
	}
	counts := make([]int, cols*rows)
	for y := 0; y < rows*cell; y++ {
		for x := 0; x < cols*cell; x++ {
			if isDark(img, margin+x, margin+y) {
				counts[(y/cell)*cols+x/cell]++
			}
		}
	}
	most := 0
	for r := 0; r+1 < rows; r++ {
		for c := 0; c+1 < cols; c++ {
			i := r*cols + c
			most = max(most, counts[i]+counts[i+1]+counts[i+cols]+counts[i+cols+1])
		}
	}
	return float64(most) / float64(4*cell*cell)
}

// WaitForButton listens on the interrupt pipe, where a press arrives as
// an 8-byte packet whose first byte has the 0x80 "pressed" flag set. The
// app doesn't use it yet; it is here for starting a scan from the
// scanner's own button.
func (s *session) WaitForButton(ctx context.Context, timeout time.Duration) (bool, error) {
	ir, ok := s.dev.(scsiusb.InterruptReader)
	if !ok {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	buf := make([]byte, buttonPacketLen)
	n, err := ir.ReadInterrupt(ctx, buf)
	if err != nil {
		if ctx.Err() != nil {
			return false, nil
		}
		return false, err
	}
	return n > 0 && buf[0]&buttonPressed != 0, nil
}

// scanSheet starts the batch with the full setup on its first sheet and
// runs the shorter one before every later sheet.
func (s *session) scanSheet(w window, quant []byte) ([][]byte, error) {
	if s.batch != nil && *s.batch != w {
		if err := s.EndBatch(context.Background()); err != nil {
			return nil, err
		}
	}
	if s.batch == nil {
		if err := control(s.dev, opReserve, flagJob); err != nil {
			return nil, err
		}
		s.batch = &w
		if err := prepare(s.dev, w, quant); err != nil {
			return nil, err
		}
	} else if err := prepareNext(s.dev, w); err != nil {
		return nil, err
	}
	return scanSheet(s.dev, w, quant)
}

// EndBatch releases the scan job held for the stack.
func (s *session) EndBatch(ctx context.Context) error {
	if s.batch == nil {
		return nil
	}
	s.batch = nil
	return control(s.dev, opRelease, flagJob)
}

// Close ends any open stack, then releases the device.
func (s *session) Close() error {
	err := errors.Join(s.EndBatch(context.Background()), s.dev.Close())
	if s.release != nil {
		s.release()
	}
	return err
}
