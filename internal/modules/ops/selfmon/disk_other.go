//go:build !unix

package selfmon

import "errors"

func diskFree(string) (free, total uint64, err error) {
	return 0, 0, errors.New("free disk space is not available on this platform")
}
