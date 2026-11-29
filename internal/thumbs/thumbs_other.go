//go:build !windows

package thumbs

import "errors"

func nativeShellThumbnail(path string, maxDim int) ([]byte, error) {
	return nil, errors.New("native shell thumbnails only available on Windows")
}
