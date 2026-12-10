//go:build !android

package engine

import (
	"errors"

	"github.com/sagernet/sing-box/experimental/libbox"
)

func fallbackFindConnectionOwner(int32, string, int32, string, int32) (*libbox.ConnectionOwner, error) {
	return nil, errors.New("android: connection owner not found")
}
