package boot

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// The private record is only accepted for this kernel boot and process
// incarnation. Neither PID reuse nor a later state.json write updates it.
func publishLoadedConfig(dir, source, effective string) error {
	if source == "" || effective == "" {
		return nil
	}
	start, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		return err
	}
	stat := string(start)
	suffix := strings.LastIndex(stat, ") ")
	if suffix < 0 {
		return errors.New("process start time unavailable")
	}
	fields := strings.Fields(stat[suffix+2:])
	if len(fields) <= 19 {
		return errors.New("process start time unavailable")
	}
	ticks, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return errors.New("invalid process start time")
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return err
	}
	record := fmt.Sprintf("%s %d %d %s %s\n", strings.TrimSpace(string(boot)), os.Getpid(), ticks, source, effective)
	tmp, err := os.CreateTemp(dir, ".loaded-config-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.WriteString(record)
	if err := errors.Join(writeErr, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, "loaded-config"))
}
