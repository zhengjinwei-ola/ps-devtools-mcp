package main

import (
	"slices"
	"testing"
)

func TestMonitorDeviceAllowlistFromPrivateEnvironment(t *testing.T) {
	t.Setenv("PS_DEVTOOLS_MONITOR_INTERFACES", " eth0 , , veth1 ")
	t.Setenv("PS_DEVTOOLS_MONITOR_BLOCK_DEVICES", " sda ")
	approved := monitorDeviceAllowlist()
	if !slices.Equal(approved.Interfaces, []string{"eth0", "veth1"}) ||
		!slices.Equal(approved.BlockDevices, []string{"sda"}) {
		t.Fatalf("approved devices: %+v", approved)
	}
	t.Setenv("PS_DEVTOOLS_MONITOR_INTERFACES", "")
	t.Setenv("PS_DEVTOOLS_MONITOR_BLOCK_DEVICES", "")
	approved = monitorDeviceAllowlist()
	if len(approved.Interfaces) != 0 || len(approved.BlockDevices) != 0 {
		t.Fatalf("default should approve no devices: %+v", approved)
	}
}
