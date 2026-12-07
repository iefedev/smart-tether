package pc

import (
	"bufio"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/sys/windows"
)

// AccessPoint keeps Windows Mobile Hotspot on via tools\mobile-hotspot.ps1
// (next to the exe's parent dir), as a child that exits when this process does.
// A Wi-Fi Direct legacy access point is not used: some phones' Wi-Fi firmware
// is unstable with it, while the Mobile Hotspot works.
//
// It can be stopped and started again: while the tunnel is paused the hotspot
// is off, because on a single-radio adapter it shares airtime with the Wi-Fi
// network Windows falls back to and slows it down several times over.
type AccessPoint struct {
	SecretFile, SSID string

	mu   sync.Mutex
	keep *exec.Cmd // the running "keep" script, nil while stopped

	// Set's worker: the state last asked for, and whether a worker is applying it.
	wantMu     sync.Mutex
	want, busy bool
}

// Set turns the hotspot on or off in the background (PowerShell takes seconds,
// longer than the tray app waits for an answer). Calls are applied in order;
// only the last one counts if several arrive while one is being applied.
func (a *AccessPoint) Set(on bool) {
	a.wantMu.Lock()
	defer a.wantMu.Unlock()
	a.want = on
	if a.busy {
		return
	}
	a.busy = true
	go func() {
		for {
			a.wantMu.Lock()
			on := a.want
			a.mu.Lock()
			done := (a.keep != nil) == on
			a.mu.Unlock()
			if done {
				a.busy = false
				a.wantMu.Unlock()
				return
			}
			a.wantMu.Unlock()
			var err error
			if on {
				err = a.Start()
			} else {
				err = a.Stop()
			}
			if err != nil {
				log.Printf("access point: %v", err)
				a.wantMu.Lock()
				if a.want == on { // don't retry in a loop; the next Set tries again
					a.busy = false
					a.wantMu.Unlock()
					return
				}
				a.wantMu.Unlock()
			}
		}
	}()
}

func (a *AccessPoint) script() (string, error) {
	exe, _ := os.Executable()
	script := filepath.Join(filepath.Dir(filepath.Dir(exe)), "tools", "mobile-hotspot.ps1")
	if _, err := os.Stat(script); err != nil {
		return "", fmt.Errorf("access point script: %w", err)
	}
	return script, nil
}

func (a *AccessPoint) command(script string, args ...string) *exec.Cmd {
	args = append([]string{"-NoProfile", "-ExecutionPolicy", "Bypass", "-File", script,
		"-AdapterId", strings.ToLower(strings.Trim(adapterGUID.String(), "{}"))}, args...)
	cmd := exec.Command("powershell", args...)
	cmd.SysProcAttr = &windows.SysProcAttr{HideWindow: true}
	cmd.Stdout = log.Writer()
	cmd.Stderr = log.Writer()
	return cmd
}

// Start runs the keep script unless it is already running.
func (a *AccessPoint) Start() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.keep != nil {
		return nil
	}
	pass, err := readPassphrase(a.SecretFile)
	if err != nil {
		return err
	}
	script, err := a.script()
	if err != nil {
		return err
	}
	cmd := a.command(script, "-Action", "keep", "-Ssid", a.SSID, "-Passphrase", pass, "-ParentPid", fmt.Sprint(os.Getpid()))
	if err := cmd.Start(); err != nil {
		return err
	}
	a.keep = cmd
	log.Printf("access point: started (pid %d)", cmd.Process.Pid)
	go cmd.Wait()
	return nil
}

// Stop ends the keep script and turns the hotspot off.
func (a *AccessPoint) Stop() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.keep == nil {
		return nil
	}
	// Killed, the script can't turn the hotspot off itself (it only does when its parent exits).
	a.keep.Process.Kill()
	a.keep = nil
	script, err := a.script()
	if err != nil {
		return err
	}
	if err := a.command(script, "-Action", "stop").Run(); err != nil {
		return fmt.Errorf("access point stop: %w", err)
	}
	log.Print("access point: stopped")
	return nil
}

// APPassphrase returns the hotspot passphrase from the ap.secret file in the data folder (for pairing).
func APPassphrase(file string) (string, error) { return readPassphrase(file) }

func readPassphrase(file string) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(strings.TrimSpace(sc.Text()), "passphrase="); ok && v != "" {
			return v, nil
		}
	}
	return "", errors.New("no passphrase= line in " + file)
}
