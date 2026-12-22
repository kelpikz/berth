//go:build !linux

package sysinfo

func readMemory() MemoryInfo {
	return MemoryInfo{Available: false}
}

func readDisk(path string) DiskInfo {
	return DiskInfo{Available: false, Path: path}
}
