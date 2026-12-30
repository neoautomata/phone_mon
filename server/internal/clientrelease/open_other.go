//go:build !unix

package clientrelease

import "os"

func openNoFollowReadOnly(path string) (*os.File, error) {
	return os.Open(path)
}

func fileIdentity(_ os.FileInfo) (dev uint64, ino uint64, ok bool) {
	return 0, 0, false
}
