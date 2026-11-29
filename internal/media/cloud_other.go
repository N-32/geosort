//go:build !windows

package media

import (
	"context"
	"io"
	"os"
)

func detectCloudStatus(path string, logicalSize int64) (bool, string) {
	if testCloudDetector != nil {
		return testCloudDetector(path, logicalSize)
	}
	return false, "local"
}

func hydrateFile(ctx context.Context, path string) error {
	if testHydrateHook != nil {
		return testHydrateHook(ctx, path)
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	buf := make([]byte, 256*1024)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		_, rerr := f.Read(buf)
		if rerr == io.EOF {
			return nil
		}
		if rerr != nil {
			return rerr
		}
	}
}
