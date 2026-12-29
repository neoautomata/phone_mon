//go:build !unix

package httpapi

import "os"

func openNoFollowReadOnly(path string) (*os.File, error) {
	return os.Open(path)
}
