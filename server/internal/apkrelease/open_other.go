//go:build !unix

package apkrelease

import "os"

func openNoFollowReadOnly(path string) (*os.File, error) {
	return os.Open(path)
}
