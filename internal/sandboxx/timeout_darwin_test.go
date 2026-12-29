//go:build darwin

package sandboxx

import (
	"syscall"
	"testing"
)

// killsGrandchildren: o grupo de processos inteiro é encerrado no cancelamento.
func killsGrandchildren() bool { return true }

func grandchildAlive(_ *testing.T, pid int) bool {
	return pid > 0 && syscall.Kill(pid, 0) == nil
}

func killGrandchild(pid int) {
	if pid > 0 {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}
