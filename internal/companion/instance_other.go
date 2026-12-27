//go:build !windows && !linux

package companion

func acquireSingleInstance() (func(), bool, error) {
	return func() {}, false, nil
}
