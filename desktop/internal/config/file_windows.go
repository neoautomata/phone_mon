//go:build windows

package config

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
		return nil, errors.New("config path must not be a symlink")
	}
	return os.Open(path)
}
