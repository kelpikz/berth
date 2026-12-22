//go:build linux

package sysinfo

import (
	"bufio"
	"math"
	"os"
	"strconv"
	"strings"
	"syscall"
)

func readMemory() MemoryInfo {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return MemoryInfo{}
	}
	defer f.Close()

	vals := make(map[string]uint64, 8)
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		key := strings.TrimSuffix(fields[0], ":")
		v, err := strconv.ParseUint(fields[1], 10, 64)
		if err == nil {
			vals[key] = v // kB
		}
	}

	memTotal := vals["MemTotal"] / 1024
	memAvail := vals["MemAvailable"] / 1024
	if memAvail == 0 {
		memAvail = (vals["MemFree"] + vals["Buffers"] + vals["Cached"]) / 1024
	}
	var memUsed uint64
	if memTotal >= memAvail {
		memUsed = memTotal - memAvail
	}

	swapTotal := vals["SwapTotal"] / 1024
	swapFree := vals["SwapFree"] / 1024
	var swapUsed uint64
	if swapTotal >= swapFree {
		swapUsed = swapTotal - swapFree
	}

	return MemoryInfo{
		Available:   memTotal > 0,
		MemTotalMB:  memTotal,
		MemUsedMB:   memUsed,
		MemAvailMB:  memAvail,
		SwapTotalMB: swapTotal,
		SwapUsedMB:  swapUsed,
		SwapFreeMB:  swapFree,
	}
}

func readDisk(path string) DiskInfo {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return DiskInfo{Path: path}
	}
	bsize := uint64(st.Bsize)
	total := st.Blocks * bsize
	free := st.Bavail * bsize
	var used uint64
	if total >= free {
		used = total - free
	}
	const gb = 1024 * 1024 * 1024
	pct := 0.0
	if total > 0 {
		pct = math.Round((float64(used)/float64(total))*1000) / 10
	}
	return DiskInfo{
		Available:   total > 0,
		Path:        path,
		TotalGB:     math.Round((float64(total)/gb)*10) / 10,
		UsedGB:      math.Round((float64(used)/gb)*10) / 10,
		FreeGB:      math.Round((float64(free)/gb)*10) / 10,
		UsedPercent: pct,
	}
}
