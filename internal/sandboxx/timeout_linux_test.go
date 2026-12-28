//go:build linux

package sandboxx

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

// killsGrandchildren: só o namespace de PID garante a morte dos netos.
func killsGrandchildren() bool { return unsharePID.Load() }

// Em host sem namespace de PID (forma antiga do bwrap) o neto sobrevive, mas
// WaitDelay ainda impede que Run fique preso aos pipes dele.
func TestRunTimeoutBoundedWithoutPIDNamespace(t *testing.T) {
	resetProbeCache()
	r := NewOSRunner()
	if probe := r.Probe(); !probe.Available {
		t.Skipf("sandbox indisponível neste host (%s): %s", probe.Mechanism, probe.Reason)
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh ausente")
	}
	prev := unsharePID.Swap(false)
	defer unsharePID.Store(prev)
	defer killGrandchild(0)

	started := time.Now()
	res, err := r.Run(context.Background(), Options{
		Argv:    []string{sh, "-c", "sleep " + grandchildSleep + " & wait"},
		WorkDir: t.TempDir(),
		Timeout: time.Second,
	})
	elapsed := time.Since(started)
	if err == nil || !res.TimedOut {
		t.Fatalf("esperado timeout: err=%v res=%+v", err, res)
	}
	if elapsed > time.Second+waitDelay+4*time.Second {
		t.Fatalf("Run demorou %s com timeout de 1s e WaitDelay de %s", elapsed, waitDelay)
	}
}

// Com --unshare-pid o PID que o script imprime é o do namespace da sandbox,
// então o neto é procurado pelo argv em /proc do host.
func grandchildAlive(t *testing.T, _ int) bool {
	t.Helper()
	return len(grandchildPIDs(t)) > 0
}

func killGrandchild(int) {
	for _, pid := range grandchildPIDs(nil) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

// grandchildPIDs lista os processos `sleep <grandchildSleep>` descendentes
// deste processo de teste.
func grandchildPIDs(t *testing.T) []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		if t != nil {
			t.Skipf("/proc ilegível: %v", err)
		}
		return nil
	}
	var out []int
	for _, e := range entries {
		pid := 0
		for _, c := range e.Name() {
			if c < '0' || c > '9' {
				pid = 0
				break
			}
			pid = pid*10 + int(c-'0')
		}
		if pid == 0 {
			continue
		}
		raw, err := os.ReadFile("/proc/" + e.Name() + "/cmdline")
		if err != nil {
			continue
		}
		argv := strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
		if len(argv) == 2 && strings.HasSuffix(argv[0], "sleep") && argv[1] == grandchildSleep && descendsFromSelf(pid) {
			out = append(out, pid)
		}
	}
	return out
}

// descendsFromSelf sobe a cadeia de pais de pid até achar este processo. Um
// órfão adotado pelo init (pai 1) também conta: é o caso de neto que vazou.
func descendsFromSelf(pid int) bool {
	self := os.Getpid()
	for hops := 0; hops < 64 && pid > 1; hops++ {
		if pid == self {
			return true
		}
		raw, err := os.ReadFile("/proc/" + itoa(pid) + "/stat")
		if err != nil {
			return false
		}
		// Formato: "pid (comm) estado ppid ..."; comm pode conter espaços.
		rest := string(raw)
		if i := strings.LastIndexByte(rest, ')'); i >= 0 {
			rest = rest[i+1:]
		}
		fields := strings.Fields(rest)
		if len(fields) < 2 {
			return false
		}
		ppid := 0
		for _, c := range fields[1] {
			ppid = ppid*10 + int(c-'0')
		}
		pid = ppid
	}
	return pid == 1 || pid == self
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
