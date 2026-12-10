//go:build !windows && !(linux && cgo)

package engine

import (
	"context"
	"errors"
)

// ModelFile is the file name of the background removal model.
const ModelFile = "isnet-general-use.onnx"

var errNoBG = errors.New("background removal is not available in this build")

// BackgroundRemovalAvailable is always false without a native backend.
func BackgroundRemovalAvailable() bool { return false }

func removeBackground(ctx context.Context, in string, frac func(float64)) (string, error) {
	return "", errNoBG
}
