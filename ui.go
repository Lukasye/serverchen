package main

import _ "embed"

// The single-page admin UI: plain HTML + JS, no build step, no external assets.
//
//go:embed ui.html
var uiHTML []byte
