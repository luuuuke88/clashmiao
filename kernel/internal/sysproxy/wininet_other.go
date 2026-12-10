//go:build !windows

package sysproxy

import "errors"

type osWininetStore struct{}

func (osWininetStore) Query() (wininetState, error) {
	return wininetState{}, errors.New("wininet unsupported on non-windows")
}

func (osWininetStore) Apply(wininetState) error {
	return errors.New("wininet unsupported on non-windows")
}
