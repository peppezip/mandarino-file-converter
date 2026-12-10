//go:build !windows && !(linux && cgo)

package engine

// No native backend on this platform/build (for example a Linux build without
// cgo): PDF actions report errNoPDF, background removal errNoBG, everything
// else works.
