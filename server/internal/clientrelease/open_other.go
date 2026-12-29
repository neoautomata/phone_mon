//go:build !unix

package clientrelease

import "os"

func openNoFollowReadOnly(path string) (*os.File, error) {
	return os.Open(path)
}
