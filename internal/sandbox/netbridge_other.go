//go:build !linux

package sandbox

func bringUpLoopback() error {
	return nil
}
