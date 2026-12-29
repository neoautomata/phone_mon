//go:build !unix

package storage

import "os"

func openSQLiteFileNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
}
