//go:build !windows

package syncclient

import (
	"errors"
	"os"
	"syscall"
)

func openReadNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}

func checkPrivateKeyMode(info os.FileInfo) error {
	if info.Mode().Perm()&0o077 != 0 {
		return errors.New("client private key file must not allow group or world access")
	}
	return nil
}
