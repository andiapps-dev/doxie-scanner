---
slug: doxie-scanner
order: 20
name: "Doxie Scanner"
title: "Doxie Pro DX400 on Linux: scan from your browser | andiApps"
description: "Use a Doxie Pro DX400 scanner on Linux with no SANE and no vendor drivers. Self-hosted Docker web app with auto-crop, OCR, PDF export and Paperless-ngx."
heading: "Use a Doxie Pro DX400 scanner on Linux"
lead: "Doxie Scanner is a self-hosted web app that talks to the DX400 directly over USB, so there is no SANE, no scanimage and no vendor software to install."
card: "Drive a Doxie Pro DX400 from the browser with no SANE and no vendor drivers. Scan, review, rotate and crop pages, and export PNG, JPEG or a combined PDF. Built for this exact scanner."
kind: "Documents · Linux"
color: blue
tags: ["Doxie Pro DX400", "Linux", "Go", "Docker", "Self-Hosted"]
command: "docker pull ghcr.io/andiapps-dev/doxie-scanner"
os: "Linux"
category: UtilitiesApplication
docker: true
desktop:
  file: desktop.png
  alt: "Doxie Scanner on a desktop: a list of scans and the pages of one scan with auto-crop badges"
phone:
  file: phone.png
  alt: "Doxie Scanner on a phone: new scan options and the list of scans"
---
## What it does

- Single and multi-page scans from the sheet feeder, duplex or simplex, started from the browser or the scanner's own button.
- Skips blank backs, crops and straightens photos and receipts, and turns pages upright.
- Rotate, crop, reorder and delete pages, and extract text with OCR.
- Export PNG, JPEG, a ZIP of images or a combined PDF, including pages picked from several scans.
- Send documents to [Paperless-ngx](https://docs.paperless-ngx.com/) with a title, date, correspondent, type and tags.
- English and Spanish interface.

## What you need

- A Doxie Pro DX400 (USB ID `2740:000c`). Other scanners, including other Doxie models, are not supported.
- Linux on amd64 with Docker.
- A folder to keep scans in, mounted at `/data`.

## Install with Docker

```
docker run -d \
  --name doxie-scanner \
  -p 8080:8080 \
  -v ./data:/data \
  -v /dev/bus/usb:/dev/bus/usb \
  --device-cgroup-rule='c 189:* rmw' \
  ghcr.io/andiapps-dev/doxie-scanner:latest
```

Then open `http://localhost:8080`. Use the volume and device rule shown rather than `--device=/dev/bus/usb`, which stops working when the scanner is unplugged and plugged back in.

There is no sign-in, so keep it on a network you trust.

Not affiliated with, endorsed by or sponsored by Doxie, Apparent Corp. or Avision. The names are used only to describe hardware compatibility. The scanner driver comes from [jasonlearst/doxie-scanner](https://github.com/jasonlearst/doxie-scanner).

Free and open source under the MIT license.
