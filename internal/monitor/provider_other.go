//go:build !linux

package monitor

func NewSystemProvider(_ ...DeviceAllowlist) *SystemProvider {
	return &SystemProvider{}
}
