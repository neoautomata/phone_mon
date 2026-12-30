//go:build windows

package syncclient

import (
	"errors"
	"os"
)

func openReadNoFollow(path string) (*os.File, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("TLS file path must not be a symlink")
	}
	return os.Open(path)
}

func checkPrivateKeyMode(_ os.FileInfo) error {
	return nil
}
