// busylight — automatic busy light control for Jabra devices.
//
// Toggles the device's busy light based on PipeWire call detection.
// Three modes: auto (follow calls), on (always), off (disabled).

package daemon

import (
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/Watchdog0x/jabridge/daemon/ipc"
	"github.com/Watchdog0x/jabridge/daemon/pipewire"
)

// DefaultBusylightHoldoff keeps the busy light steady briefly when a call ends
// so short PipeWire stream switches or reconnects do not flicker the LED.
const DefaultBusylightHoldoff = 4 * time.Second

var busylightRetryBackoffs = []time.Duration{
	2 * time.Second,
	5 * time.Second,
	15 * time.Second,
	30 * time.Second,
	60 * time.Second,
}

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

// BusylightOptions customizes timing hooks for deterministic testing.
type BusylightOptions struct {
	Holdoff   time.Duration
	Now       func() time.Time
	AfterFunc func(time.Duration, func()) *time.Timer
}

// BusylightController manages busy light state based on call detection.
// Lock ordering invariant: ioMu may be acquired before mu, and mu is never
// held across sender.SetBusylight or while acquiring ioMu.
type BusylightController struct {
	ioMu          sync.Mutex
	mu            sync.Mutex
	mode          BusylightMode
	lightOn       bool // last hardware-confirmed physical LED state
	desiredOn     bool // desired physical LED state (includes active holdoff)
	callState     pipewire.CallState
	sender        BusylightSender
	holdoff       time.Duration
	now           func() time.Time
	afterFunc     func(time.Duration, func()) *time.Timer
	holdoffActive bool
	holdoffGen    uint64
	holdoffTimer  *time.Timer
	nextRetryAt   time.Time
	retryFailures int
	timerWG       sync.WaitGroup
}

// NewBusylightController creates a controller with the default call-end holdoff.
func NewBusylightController(sender BusylightSender) *BusylightController {
	return NewBusylightControllerWithOptions(sender, BusylightOptions{
		Holdoff: DefaultBusylightHoldoff,
	})
}

// NewBusylightControllerWithOptions creates a controller with explicit timing options.
func NewBusylightControllerWithOptions(sender BusylightSender, opts BusylightOptions) *BusylightController {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	afterFn := opts.AfterFunc
	if afterFn == nil {
		afterFn = time.AfterFunc
	}
	return &BusylightController{
		mode:      BusylightAuto,
		sender:    sender,
		holdoff:   opts.Holdoff,
		now:       nowFn,
		afterFunc: afterFn,
	}
}

func desiredForMode(mode BusylightMode, inCall bool) bool {
	switch mode {
	case BusylightOn:
		return true
	case BusylightOff:
		return false
	case BusylightAuto:
		return inCall
	default:
		return false
	}
}

// SetMode changes the busy light mode and immediately applies it.
// Manual mode changes skip call-end holdoff and roll back on hardware errors.
func (c *BusylightController) SetMode(mode BusylightMode) error {
	c.ioMu.Lock()
	defer c.ioMu.Unlock()

	c.mu.Lock()
	target := desiredForMode(mode, c.callState.InCall)
	needWrite := mode != BusylightAuto || target != c.lightOn
	c.mu.Unlock()

	if needWrite && c.sender != nil {
		if err := c.sender.SetBusylight(target); err != nil {
			return err
		}
	}

	c.mu.Lock()
	c.mode = mode
	c.cancelHoldoffLocked()
	if needWrite {
		c.lightOn = target
	}
	c.resetRetryLocked()
	c.desiredOn = desiredForMode(c.mode, c.callState.InCall)
	needsReconcile := c.mode == BusylightAuto && c.desiredOn != c.lightOn
	c.mu.Unlock()

	if needsReconcile {
		c.applyBestEffortLocked(false)
	}
	return nil
}

// Mode returns the current mode without blocking on hardware I/O.
func (c *BusylightController) Mode() BusylightMode {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mode
}

// IsOn returns the last confirmed physical light state without blocking on hardware I/O.
func (c *BusylightController) IsOn() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lightOn
}

// Status returns the current mode, physical light state, and detected call state
// without blocking on hardware I/O.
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

// RetryDue returns true when physical and desired LED states disagree and the
// retry backoff deadline has elapsed.
func (c *BusylightController) RetryDue() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lightOn != c.desiredOn && !c.now().Before(c.nextRetryAt)
}

// UpdateCallState records the latest call state and updates desired LED state /
// call-end holdoff without performing hardware I/O. Returns true when an
// immediate hardware Sync is needed.
func (c *BusylightController) UpdateCallState(state pipewire.CallState) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.callState = state
	if c.mode != BusylightAuto {
		return false
	}

	if state.InCall {
		wasDesired := c.desiredOn
		c.cancelHoldoffLocked()
		c.desiredOn = true
		if !wasDesired {
			c.resetRetryLocked()
		}
		return !c.lightOn
	}

	if !c.lightOn {
		c.cancelHoldoffLocked()
		c.desiredOn = false
		c.resetRetryLocked()
		return false
	}

	if c.holdoff <= 0 {
		c.cancelHoldoffLocked()
		c.desiredOn = false
		c.resetRetryLocked()
		return true
	}

	if !c.holdoffActive {
		c.startHoldoffLocked()
	}
	return false
}

// OnCallStateChange records the latest call state and synchronously applies
// any immediate LED transition (call start, or call end when holdoff is zero).
func (c *BusylightController) OnCallStateChange(state pipewire.CallState) {
	if c.UpdateCallState(state) {
		c.Sync()
	}
}

// Sync reconciles hardware with desired state when out of sync and retry backoff
// has elapsed. No-op fast path acquires only mu.
func (c *BusylightController) Sync() {
	c.mu.Lock()
	if c.lightOn == c.desiredOn || c.now().Before(c.nextRetryAt) {
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()

	c.ioMu.Lock()
	defer c.ioMu.Unlock()

	c.mu.Lock()
	if c.lightOn == c.desiredOn || c.now().Before(c.nextRetryAt) {
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()

	c.applyBestEffortLocked(false)
}

// OnDeviceAttached resets retry backoff and immediately re-applies the busylight
// when desiredOn is true (a power-cycled or freshly attached headset resets its
// LED to off) or when a previous turn-off write failed. Does no HID I/O when idle.
func (c *BusylightController) OnDeviceAttached() {
	c.ioMu.Lock()
	defer c.ioMu.Unlock()

	c.mu.Lock()
	c.resetRetryLocked()
	force := c.desiredOn
	needWrite := force || c.lightOn != c.desiredOn
	c.mu.Unlock()

	if needWrite {
		c.applyBestEffortLocked(force)
	}
}

// MarkHeadsetsDetached clears the confirmed physical LED state when no headset
// remains attached so Status stays truthful and reconnect re-applies cleanly.
func (c *BusylightController) MarkHeadsetsDetached() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lightOn = false
}

// Shutdown cancels pending holdoff timers and performs a best-effort immediate
// turn-off if this controller left the busylight on.
func (c *BusylightController) Shutdown() {
	c.ioMu.Lock()
	c.mu.Lock()
	c.cancelHoldoffLocked()
	c.desiredOn = false
	c.resetRetryLocked()
	shouldTurnOff := c.lightOn
	c.mu.Unlock()

	if shouldTurnOff {
		var err error
		if c.sender != nil {
			err = c.sender.SetBusylight(false)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "[busylight] shutdown off error: %v\n", err)
		} else {
			c.mu.Lock()
			c.lightOn = false
			c.mu.Unlock()
		}
	}
	c.ioMu.Unlock()

	// Wait outside both locks for any already-fired holdoff callback to exit.
	c.timerWG.Wait()
}

func (c *BusylightController) startHoldoffLocked() {
	c.cancelHoldoffLocked()
	c.holdoffActive = true
	gen := c.holdoffGen
	c.timerWG.Add(1)
	c.holdoffTimer = c.afterFunc(c.holdoff, func() {
		c.onHoldoffExpired(gen)
	})
}

func (c *BusylightController) cancelHoldoffLocked() {
	c.holdoffActive = false
	c.holdoffGen++
	if c.holdoffTimer != nil {
		if c.holdoffTimer.Stop() {
			c.timerWG.Done()
		}
		c.holdoffTimer = nil
	}
}

func (c *BusylightController) onHoldoffExpired(gen uint64) {
	defer c.timerWG.Done()

	c.mu.Lock()
	if !c.holdoffActive || c.holdoffGen != gen {
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()

	c.ioMu.Lock()
	defer c.ioMu.Unlock()

	c.mu.Lock()
	if !c.holdoffActive || c.holdoffGen != gen {
		c.mu.Unlock()
		return
	}
	c.holdoffActive = false
	c.holdoffTimer = nil
	c.desiredOn = false
	c.resetRetryLocked()
	needWrite := c.lightOn
	c.mu.Unlock()

	if needWrite {
		c.applyBestEffortLocked(false)
	}
}

func (c *BusylightController) applyBestEffortLocked(force bool) {
	for range 2 {
		c.mu.Lock()
		want := c.desiredOn
		if !force && c.lightOn == want {
			c.mu.Unlock()
			return
		}
		inCallApp := c.callState.AppName
		mode := c.mode
		c.mu.Unlock()

		var err error
		if c.sender != nil {
			err = c.sender.SetBusylight(want)
		}

		c.mu.Lock()
		if err != nil {
			if force && c.lightOn == want {
				c.lightOn = !want
			}
			c.recordFailureLocked(c.now())
			c.mu.Unlock()
			fmt.Fprintf(os.Stderr, "[busylight] GNP error: %v\n", err)
			return
		}
		c.lightOn = want
		c.resetRetryLocked()
		if mode == BusylightAuto {
			if want {
				fmt.Fprintf(os.Stderr, "[busylight] auto ON — call from %s\n", inCallApp)
			} else {
				fmt.Fprintln(os.Stderr, "[busylight] auto OFF — call ended")
			}
		}
		if c.desiredOn == c.lightOn {
			c.mu.Unlock()
			return
		}
		force = false
		c.mu.Unlock()
	}
}

func (c *BusylightController) resetRetryLocked() {
	c.retryFailures = 0
	c.nextRetryAt = time.Time{}
}

func (c *BusylightController) recordFailureLocked(now time.Time) {
	idx := c.retryFailures
	if idx >= len(busylightRetryBackoffs) {
		idx = len(busylightRetryBackoffs) - 1
	}
	c.retryFailures++
	c.nextRetryAt = now.Add(busylightRetryBackoffs[idx])
}
