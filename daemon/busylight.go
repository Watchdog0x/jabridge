// busylight — automatic busy light control for Jabra devices.
//
// Toggles the device's busy light based on PipeWire call detection.
// Three modes: auto (follow calls), on (always), off (disabled).

package daemon

import (
	"fmt"
	"os"
	"sync"

	"github.com/Watchdog0x/jabridge/daemon/ipc"
	"github.com/Watchdog0x/jabridge/daemon/pipewire"
)

// BusylightMode controls how the busy light behaves.
type BusylightMode int

const (
	BusylightAuto BusylightMode = iota // follow call state
	BusylightOn                        // always on
	BusylightOff                       // always off
)

func (m BusylightMode) String() string {
	switch m {
	case BusylightAuto:
		return "auto"
	case BusylightOn:
		return "on"
	case BusylightOff:
		return "off"
	}
	return "unknown"
}

// ParseBusylightMode converts a string to a BusylightMode.
func ParseBusylightMode(s string) (BusylightMode, error) {
	switch s {
	case "auto":
		return BusylightAuto, nil
	case "on":
		return BusylightOn, nil
	case "off":
		return BusylightOff, nil
	}
	return BusylightOff, fmt.Errorf("unknown busylight mode: %q (use auto/on/off)", s)
}

// BusylightSender is the interface for sending busy light commands to hardware.
// Implementations: real GNP sender (jabraApi.go) or mock (tests).
type BusylightSender interface {
	SetBusylight(on bool) error
}

// BusylightController manages busy light state based on call detection.
type BusylightController struct {
	mu        sync.Mutex
	mode      BusylightMode
	lightOn   bool // current physical state
	callState pipewire.CallState
	sender    BusylightSender
}

// NewBusylightController creates a controller with the given sender.
func NewBusylightController(sender BusylightSender) *BusylightController {
	return &BusylightController{
		mode:   BusylightAuto,
		sender: sender,
	}
}

// SetMode changes the busy light mode and immediately applies it.
func (c *BusylightController) SetMode(mode BusylightMode) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	oldMode := c.mode
	c.mode = mode

	var err error
	switch mode {
	case BusylightOn:
		err = c.setLight(true)
	case BusylightOff:
		err = c.setLight(false)
	case BusylightAuto:
		if c.callState.InCall && !c.lightOn {
			err = c.setLight(true)
		} else if !c.callState.InCall && c.lightOn {
			err = c.setLight(false)
		}
	}
	if err != nil {
		c.mode = oldMode
		return err
	}
	return nil
}

// Mode returns the current mode.
func (c *BusylightController) Mode() BusylightMode {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mode
}

// IsOn returns the current physical light state.
func (c *BusylightController) IsOn() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lightOn
}

// Status returns the current mode, physical light state, and detected call state.
func (c *BusylightController) Status() ipc.BusylightStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	app := ""
	if c.callState.InCall {
		app = c.callState.AppName
	}
	return ipc.BusylightStatus{
		Mode:   c.mode.String(),
		Active: c.lightOn,
		On:     c.lightOn,
		InCall: c.callState.InCall,
		App:    app,
	}
}

// Shutdown performs a best-effort turn off if this controller left the busylight on.
func (c *BusylightController) Shutdown() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.lightOn {
		return
	}
	if err := c.setLight(false); err != nil {
		fmt.Fprintf(os.Stderr, "[busylight] shutdown off error: %v\n", err)
	}
}

// OnCallStateChange is the callback for the PipeWire monitor.
// It remembers the latest call state and toggles the busy light when in auto mode.
func (c *BusylightController) OnCallStateChange(state pipewire.CallState) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.callState = state

	if c.mode != BusylightAuto {
		return // manual mode — call state is stored for when auto mode resumes
	}

	if state.InCall && !c.lightOn {
		if err := c.setLight(true); err != nil {
			fmt.Fprintf(os.Stderr, "[busylight] GNP error: %v\n", err)
		} else {
			fmt.Fprintf(os.Stderr, "[busylight] auto ON — call from %s\n", state.AppName)
		}
	} else if !state.InCall && c.lightOn {
		if err := c.setLight(false); err != nil {
			fmt.Fprintf(os.Stderr, "[busylight] GNP error: %v\n", err)
		} else {
			fmt.Fprintln(os.Stderr, "[busylight] auto OFF — call ended")
		}
	}
}

func (c *BusylightController) setLight(on bool) error {
	if c.sender != nil {
		if err := c.sender.SetBusylight(on); err != nil {
			return err
		}
	}
	c.lightOn = on
	return nil
}
