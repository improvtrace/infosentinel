// Package frontend embeds the build artifacts of the web console (an SPA built with Vite + React + TS).
//
// go:embed cannot reference files outside the package directory, so the frontend directory provides the embed point itself;
// the backend's UI layer (server) only reads the DistFS exported by this package.
// dist/ is produced by `make frontend` (vite build); a build is kept in the repo
// so that go build still works without a Node environment.
package frontend

import "embed"

// DistFS holds the web console build artifacts (frontend/dist).
//
//go:embed all:dist
var DistFS embed.FS
