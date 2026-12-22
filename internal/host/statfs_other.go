//go:build !linux

package host

import "errors"

func statfs(string) (total, avail float64, err error) {
	return 0, 0, errors.New("not supported on this platform")
}
