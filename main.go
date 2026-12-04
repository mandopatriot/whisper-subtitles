// Command whisper-subtitles is the Whisper Subtitles plugin for HolyArrs.
// HolyArrs's catalog builds it from the repository root with go build, so
// this stays here; the plugin itself is in internal/plugin.
package main

import "whisper-subtitles/internal/plugin"

func main() { plugin.Main() }
