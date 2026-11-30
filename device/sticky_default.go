//go:build !linux

package device

import (
	"github.com/gilles67/interguard/conn"
	"github.com/gilles67/interguard/rwcancel"
)

func (device *Device) startRouteListener(_ conn.Bind) (*rwcancel.RWCancel, error) {
	return nil, nil
}
