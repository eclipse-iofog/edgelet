//go:build !linux && !darwin

package format

import "errors"

func cloneFile(string, string) error {
	return errors.New("file clone is not supported")
}
