# Real-Time Vision Subtitle Overlay (`realtime-subtitle-overlay`)

A low-latency Windows desktop overlay application built with **Go**, **Wails v2**, and **JavaScript**, capturing live screen regions and streaming real-time vision OCR/translation via **Google Gemini SSE API**.

## Key Features

- **Zero-Copy / Fast Windows Screen Capture**: Native Windows screen capture (`capture_windows.go`) combined with perceptual hashing (`dHash`) deduplication and an LRU translation cache (`detector.go`, `gemini_client.go`) to minimize redundant API calls and latency.
- **SSE Streaming Translation**: Streams token-by-token translations over Server-Sent Events with configurable glossary injection and dialogue history context.
- **Global Hotkeys & Overlay UI**: Lightweight frameless transparent overlay (`frontend/`) paired with Windows global hotkeys (`hotkeys_windows.go`) for toggling capture, locking click-through, and switching profiles.
- **Unit-Tested Detection Core**: Includes Go unit tests covering frame change detection (`detector_test.go`).

## Project Structure

```text
├── app.go                 # Wails application lifecycle & desktop bridge
├── capture_windows.go     # Windows screen region capture
├── detector.go            # Perceptual dHash & scene-change detection
├── detector_test.go       # Unit tests for frame change detection
├── gemini_client.go       # Streaming Gemini Vision SSE client & LRU cache
├── hotkeys_windows.go     # Global Windows hotkey hooks
├── main.go                # Wails entrypoint
└── frontend/              # Overlay UI source & generated Wails bindings
```

## Quick Start

1. Configure your API key via the in-app settings or environment variable (see `.env.example`):
   ```bash
   export GEMINI_API_KEY=your_api_key_here
   ```
2. Run Go unit tests:
   ```bash
   go test ./...
   ```
3. Run in Wails development mode:
   ```bash
   wails dev
   ```
