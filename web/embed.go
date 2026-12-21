package webassets

import "embed"

// FS embeds the timing overlay and admin dashboard HTML/CSS/JS assets directly into the binary.
//
//go:embed overlay/* admin/*
var FS embed.FS

