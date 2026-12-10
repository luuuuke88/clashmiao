package sysproxy

import (
	"context"
	"fmt"
)

type wininetState struct {
	Flags         uint32
	ProxyServer   string
	ProxyBypass   string
	AutoConfigURL string
}

type wininetStore interface {
	Query() (wininetState, error)
	Apply(st wininetState) error
}

type windowsDriver struct {
	store wininetStore
}

func (d windowsDriver) Capture(_ context.Context) (*Snapshot, error) {
	if d.store == nil {
		return nil, fmt.Errorf("sysproxy windows: nil wininet store")
	}
	st, err := d.store.Query()
	if err != nil {
		return nil, fmt.Errorf("sysproxy windows query wininet: %w", err)
	}
	return &Snapshot{GOOS: "windows", Windows: &st}, nil
}

func (d windowsDriver) Restore(_ context.Context, s *Snapshot) error {
	if s.Windows == nil {
		return nil
	}
	if d.store == nil {
		return fmt.Errorf("sysproxy windows: nil wininet store")
	}
	return d.store.Apply(*s.Windows)
}
