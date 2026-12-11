package collector

import "testing"

// TestKindOf__ClassifiesEachBlockDeviceFamily covers the classification the
// device fact reports as its kind: the kernel names the family in the device's
// name, and each family maps to one kind.
func TestKindOf__ClassifiesEachBlockDeviceFamily(t *testing.T) {
	families := map[string]string{
		"loop0": "loop",
		"zram0": "memory",
		"sr0":   "optical",
		"md0":   "raid",
		"dm-0":  "mapped",
		"nbd0":  "network",
		"rbd0":  "network",
		"sda":   "disk",
	}
	for name, want := range families {
		if got := kindOf(name); got != want {
			t.Errorf("kindOf(%q) = %q, want %q", name, got, want)
		}
	}
}

// TestSysfsSourceRoot__FallsBackToTheRunningKernelTree covers the mount point
// the source reads: an empty Root means the running kernel's own tree.
func TestSysfsSourceRoot__FallsBackToTheRunningKernelTree(t *testing.T) {
	if got := (SysfsSource{}).root(); got != sysfsRoot {
		t.Fatalf("root(empty) = %q, want %q", got, sysfsRoot)
	}
	if got := (SysfsSource{Root: "/custom/sys"}).root(); got != "/custom/sys" {
		t.Fatalf("root(/custom/sys) = %q, want /custom/sys", got)
	}
}
