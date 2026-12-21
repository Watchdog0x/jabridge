// busylight — automatic busy light control for Jabra devices.
//
// Toggles the device's busy light based on PipeWire call detection.
// Three modes: auto (follow calls), on (always), off (disabled).

package daemon

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/Watchdog0x/jabridge/daemon/ipc"
	"github.com/Watchdog0x/jabridge/daemon/pipewire"
)

// DefaultBusylightHoldoff keeps the busy light steady briefly when a call ends
// so short PipeWire stream switches or reconnects do not flicker the LED.
const DefaultBusylightHoldoff = 4 * time.Second

const maxBusylightReconcileSteps = 8

var (
	errBusylightClosed = errors.New("busylight controller is stopped")

	busylightRetryBackoffs = []time.Duration{
		2 * time.Second,
		5 * time.Second,
		15 * time.Second,
		30 * time.Second,
		60 * time.Second,
	}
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

// BusylightTarget identifies a specific physical device instance so switching
// headsets or shutting down can turn off previously illuminated devices cleanly.
type BusylightTarget struct {
	ID       uint16
	Instance string
}

// TargetedBusylightSender is optionally implemented by senders that support
// addressing a specific connected Jabra device instance.
type TargetedBusylightSender interface {
	SetBusylightTarget(target BusylightTarget, on bool) error
}

// BusylightOptions customizes timing hooks for deterministic testing.
type BusylightOptions struct {
	Holdoff   time.Duration
	Now       func() time.Time
	AfterFunc func(time.Duration, func()) *time.Timer
}

// BusylightController manages busy light state based on call detection.
// Lock ordering invariant: ioMu may be acquired before mu, and mu is never
// held across sender I/O or while acquiring ioMu.
type BusylightController struct {
	ioMu           sync.Mutex
	mu             sync.Mutex
	mode           BusylightMode
	lightOn        bool // confirmed physical LED state on the active target
	desiredOn      bool // desired physical LED state (includes active holdoff)
	syncDirty      bool // true when hardware must be re-synced even if lightOn == desiredOn
	detached       bool // true after MarkHeadsetsDetached until attach/target update
	closed         bool // terminal flag set by Shutdown()
	targetGen      uint64
	inFlight       bool
	inFlightWant   bool
	hasTargetTrack bool
	hasTarget      bool
	currentTarget  BusylightTarget
	reachable      map[BusylightTarget]bool
	litTargets     map[BusylightTarget]bool
	callState      pipewire.CallState
	sender         BusylightSender
	holdoff        time.Duration
	now            func() time.Time
	afterFunc      func(time.Duration, func()) *time.Timer
	holdoffActive  bool
	holdoffGen     uint64
	holdoffTimer   *time.Timer
	nextRetryAt    time.Time
	retryFailures  int
	timerWG        sync.WaitGroup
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
		mode:       BusylightAuto,
		sender:     sender,
		holdoff:    opts.Holdoff,
		now:        nowFn,
		afterFunc:  afterFn,
		litTargets: make(map[BusylightTarget]bool),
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

func (c *BusylightController) targetedSender() (TargetedBusylightSender, bool) {
	ts, ok := c.sender.(TargetedBusylightSender)
	return ts, ok
}

func (c *BusylightController) sendToTarget(target BusylightTarget, hasTarget bool, on bool) error {
	if c.sender == nil {
		return nil
	}
	if ts, ok := c.targetedSender(); ok && hasTarget {
		return ts.SetBusylightTarget(target, on)
	}
	return c.sender.SetBusylight(on)
}

// SetMode changes the busy light mode and immediately applies it.
// Manual mode changes skip call-end holdoff and roll back on initial write errors.
func (c *BusylightController) SetMode(mode BusylightMode) error {
	c.ioMu.Lock()
	defer c.ioMu.Unlock()

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return errBusylightClosed
	}
	targetOn := desiredForMode(mode, c.callState.InCall)
	needWrite := mode != BusylightAuto || targetOn != c.lightOn || c.syncDirty
	writeTarget := c.currentTarget
	writeHasTarget := c.hasTargetTrack && c.hasTarget
	writeGen := c.targetGen
	if needWrite {
		c.inFlight = true
		c.inFlightWant = targetOn
	}
	c.mu.Unlock()

	var writeErr error
	if needWrite {
		writeErr = c.sendToTarget(writeTarget, writeHasTarget, targetOn)
	}

	c.mu.Lock()
	c.inFlight = false
	if writeErr != nil {
		c.mu.Unlock()
		return writeErr
	}
	if c.closed {
		c.mu.Unlock()
		return errBusylightClosed
	}
	c.mode = mode
	c.detached = false
	c.cancelHoldoffLocked()
	if needWrite {
		c.recordWriteSuccessLocked(writeTarget, writeHasTarget, writeGen, targetOn)
	}
	c.resetRetryLocked()
	c.desiredOn = desiredForMode(c.mode, c.callState.InCall)
	needsReconcile := c.needsWorkLocked()
	c.mu.Unlock()

	if needsReconcile {
		return c.applyBestEffortLocked()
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

// RetryDue returns true when hardware reconciliation is needed, an eligible
// device is reachable (or untargeted mode is active), and backoff has elapsed.
func (c *BusylightController) RetryDue() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || !c.needsWorkLocked() {
		return false
	}
	if (c.detached || (c.hasTargetTrack && !c.hasTarget)) && !c.hasStaleLitTargetLocked() {
		return false
	}
	return !c.now().Before(c.nextRetryAt)
}

// UpdateCallState records the latest call state and updates desired LED state /
// call-end holdoff without performing hardware I/O. Returns true when an
// immediate hardware Sync is needed.
func (c *BusylightController) UpdateCallState(state pipewire.CallState) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.callState = state
	if c.closed || c.mode != BusylightAuto {
		return false
	}

	if state.InCall {
		wasDesired := c.desiredOn
		c.cancelHoldoffLocked()
		c.desiredOn = true
		if !wasDesired {
			c.resetRetryLocked()
		}
		if (c.detached || (c.hasTargetTrack && !c.hasTarget)) && !c.hasStaleLitTargetLocked() {
			return false
		}
		return !c.lightOn || c.syncDirty || (c.inFlight && !c.inFlightWant)
	}

	effectivelyOff := !c.lightOn || (c.inFlight && !c.inFlightWant)
	if effectivelyOff {
		c.cancelHoldoffLocked()
		c.desiredOn = false
		c.syncDirty = false
		c.resetRetryLocked()
		return c.hasStaleLitTargetLocked()
	}

	if c.holdoff <= 0 {
		c.cancelHoldoffLocked()
		c.desiredOn = false
		c.syncDirty = false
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

// UpdateTargets records the effective busylight target and currently reachable
// device set without doing HID I/O. When reattach is true (device attached,
// replaced, or selected), retry backoff resets and desired ON is marked dirty
// so the newly attached/selected device is illuminated immediately while any
// previously lit reachable device is turned off.
func (c *BusylightController) UpdateTargets(
	active BusylightTarget,
	hasActive bool,
	reachable map[BusylightTarget]bool,
	reattach bool,
) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.closed {
		return false
	}

	c.hasTargetTrack = true
	nextReachable := make(map[BusylightTarget]bool, len(reachable))
	for target, ok := range reachable {
		if ok {
			nextReachable[target] = true
		}
	}
	c.reachable = nextReachable

	for lit := range c.litTargets {
		if !c.reachable[lit] {
			delete(c.litTargets, lit)
		}
	}

	targetChanged := c.hasTarget != hasActive || (hasActive && c.currentTarget != active)
	c.hasTarget = hasActive
	c.currentTarget = active
	c.detached = !hasActive

	if targetChanged || reattach {
		c.targetGen++
	}

	if !hasActive {
		c.lightOn = false
		c.syncDirty = false
		c.resetRetryLocked()
		return false
	}

	if targetChanged {
		if _, targeted := c.targetedSender(); targeted {
			c.lightOn = c.litTargets[active]
		} else {
			c.lightOn = false
		}
		if !reattach && c.desiredOn && !c.lightOn {
			// A headset detached leaving a fallback target already present:
			// avoid hammering it on the detach tick; retry after normal backoff.
			c.nextRetryAt = c.now().Add(busylightRetryBackoffs[0])
		}
	}

	if reattach {
		c.resetRetryLocked()
		if c.desiredOn {
			c.syncDirty = true
		}
	}

	if c.hasStaleLitTargetLocked() {
		c.resetRetryLocked()
		return true
	}
	return reattach && c.needsWorkLocked()
}

// Sync reconciles hardware with desired state when out of sync and retry backoff
// has elapsed. No-op fast path acquires only mu.
func (c *BusylightController) Sync() {
	c.mu.Lock()
	if c.closed || !c.needsWorkLocked() ||
		((c.detached || (c.hasTargetTrack && !c.hasTarget)) && !c.hasStaleLitTargetLocked()) ||
		c.now().Before(c.nextRetryAt) {
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()

	c.ioMu.Lock()
	defer c.ioMu.Unlock()

	c.mu.Lock()
	if c.closed || !c.needsWorkLocked() ||
		((c.detached || (c.hasTargetTrack && !c.hasTarget)) && !c.hasStaleLitTargetLocked()) ||
		c.now().Before(c.nextRetryAt) {
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()

	_ = c.applyBestEffortLocked()
}

// OnDeviceAttached resets retry backoff and immediately re-applies the busylight
// when desiredOn is true (a power-cycled or freshly attached headset resets its
// LED to off), turns off any stale previously lit headset, or retries a failed
// turn-off write. Does no HID I/O when idle.
func (c *BusylightController) OnDeviceAttached() {
	c.ioMu.Lock()
	defer c.ioMu.Unlock()

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.detached = false
	c.resetRetryLocked()
	if c.desiredOn {
		c.syncDirty = true
	}
	needWrite := c.needsWorkLocked() && (!c.hasTargetTrack || c.hasTarget || c.hasStaleLitTargetLocked())
	c.mu.Unlock()

	if needWrite {
		_ = c.applyBestEffortLocked()
	}
}

// MarkHeadsetsDetached clears confirmed physical LED state when no eligible
// target remains attached and advances targetGen so stale in-flight completions
// cannot overwrite the detached state.
func (c *BusylightController) MarkHeadsetsDetached() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.detached = true
	c.targetGen++
	c.lightOn = false
	c.syncDirty = false
	clear(c.litTargets)
}

// Shutdown permanently stops future timers, mode changes, and retries, and
// performs a best-effort immediate turn-off for any illuminated device(s).
// Safe to call multiple times.
func (c *BusylightController) Shutdown() {
	c.ioMu.Lock()
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		c.ioMu.Unlock()
		c.timerWG.Wait()
		return
	}
	c.closed = true
	c.cancelHoldoffLocked()
	c.desiredOn = false
	c.syncDirty = false
	c.resetRetryLocked()

	var targetsToClear []BusylightTarget
	_, targeted := c.targetedSender()
	if targeted {
		for lit := range c.litTargets {
			if !c.hasTargetTrack || c.reachable[lit] {
				targetsToClear = append(targetsToClear, lit)
			}
		}
		if c.lightOn && c.hasTarget && !c.litTargets[c.currentTarget] {
			targetsToClear = append(targetsToClear, c.currentTarget)
		}
		sort.Slice(targetsToClear, func(i, j int) bool {
			if targetsToClear[i].ID != targetsToClear[j].ID {
				return targetsToClear[i].ID < targetsToClear[j].ID
			}
			return targetsToClear[i].Instance < targetsToClear[j].Instance
		})
	}
	shouldUntargetedOff := !targeted && c.lightOn
	c.mu.Unlock()

	if targeted {
		ts, _ := c.targetedSender()
		allCleared := true
		for _, target := range targetsToClear {
			if err := ts.SetBusylightTarget(target, false); err != nil {
				allCleared = false
				fmt.Fprintf(os.Stderr, "[busylight] shutdown off error: %v\n", err)
			} else {
				c.mu.Lock()
				delete(c.litTargets, target)
				c.mu.Unlock()
			}
		}
		if allCleared {
			c.mu.Lock()
			c.lightOn = false
			c.mu.Unlock()
		}
	} else if shouldUntargetedOff {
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
	if c.closed || !c.holdoffActive || c.holdoffGen != gen {
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()

	c.ioMu.Lock()
	defer c.ioMu.Unlock()

	c.mu.Lock()
	if c.closed || !c.holdoffActive || c.holdoffGen != gen {
		c.mu.Unlock()
		return
	}
	c.holdoffActive = false
	c.holdoffTimer = nil
	c.desiredOn = false
	c.syncDirty = false
	c.resetRetryLocked()
	needWrite := c.lightOn || c.hasStaleLitTargetLocked()
	c.mu.Unlock()

	if needWrite {
		_ = c.applyBestEffortLocked()
	}
}

func (c *BusylightController) applyBestEffortLocked() error {
	for range maxBusylightReconcileSteps {
		c.mu.Lock()
		if c.closed {
			c.mu.Unlock()
			return nil
		}

		// First turn off any still-reachable previously illuminated device
		// before updating the newly selected target.
		if stale, ok := c.nextStaleLitTargetLocked(); ok {
			c.inFlight = true
			c.inFlightWant = false
			c.mu.Unlock()

			ts, _ := c.targetedSender()
			err := ts.SetBusylightTarget(stale, false)

			c.mu.Lock()
			c.inFlight = false
			if err != nil {
				c.recordFailureLocked(c.now())
				c.mu.Unlock()
				fmt.Fprintf(os.Stderr, "[busylight] GNP error: %v\n", err)
				return err
			}
			delete(c.litTargets, stale)
			c.resetRetryLocked()
			c.mu.Unlock()
			continue
		}

		if c.detached || (c.hasTargetTrack && !c.hasTarget) {
			c.mu.Unlock()
			return nil
		}
		want := c.desiredOn
		if !c.syncDirty && c.lightOn == want {
			c.mu.Unlock()
			return nil
		}
		writeTarget := c.currentTarget
		writeHasTarget := c.hasTargetTrack && c.hasTarget
		writeGen := c.targetGen
		inCallApp := c.callState.AppName
		mode := c.mode
		c.inFlight = true
		c.inFlightWant = want
		c.mu.Unlock()

		err := c.sendToTarget(writeTarget, writeHasTarget, want)

		c.mu.Lock()
		c.inFlight = false
		if err != nil {
			// Never corrupt confirmed lightOn on a failed forced write; syncDirty
			// stays set (or lightOn != desiredOn) so retries and OFF still run.
			c.recordFailureLocked(c.now())
			c.mu.Unlock()
			fmt.Fprintf(os.Stderr, "[busylight] GNP error: %v\n", err)
			return err
		}

		sameGen := c.targetGen == writeGen
		c.recordWriteSuccessLocked(writeTarget, writeHasTarget, writeGen, want)
		c.resetRetryLocked()
		if sameGen && mode == BusylightAuto {
			if want {
				fmt.Fprintf(os.Stderr, "[busylight] auto ON — call from %s\n", inCallApp)
			} else {
				fmt.Fprintln(os.Stderr, "[busylight] auto OFF — call ended")
			}
		}
		if c.closed || !c.needsWorkLocked() {
			c.mu.Unlock()
			return nil
		}
		c.mu.Unlock()
	}
	return nil
}

func (c *BusylightController) recordWriteSuccessLocked(
	writeTarget BusylightTarget,
	writeHasTarget bool,
	writeGen uint64,
	want bool,
) {
	if _, targeted := c.targetedSender(); targeted && writeHasTarget {
		if want {
			if !c.hasTargetTrack || c.reachable[writeTarget] {
				c.litTargets[writeTarget] = true
			}
		} else {
			delete(c.litTargets, writeTarget)
		}
	}
	if c.targetGen == writeGen {
		c.lightOn = want
		c.syncDirty = false
	}
}

func (c *BusylightController) needsWorkLocked() bool {
	return c.lightOn != c.desiredOn || c.syncDirty || c.hasStaleLitTargetLocked()
}

func (c *BusylightController) hasStaleLitTargetLocked() bool {
	_, ok := c.nextStaleLitTargetLocked()
	return ok
}

func (c *BusylightController) nextStaleLitTargetLocked() (BusylightTarget, bool) {
	if _, targeted := c.targetedSender(); !targeted || len(c.litTargets) == 0 {
		return BusylightTarget{}, false
	}
	var found bool
	var best BusylightTarget
	for lit := range c.litTargets {
		if c.hasTarget && lit == c.currentTarget {
			continue
		}
		if c.hasTargetTrack && !c.reachable[lit] {
			continue
		}
		if !found || lit.ID < best.ID || (lit.ID == best.ID && lit.Instance < best.Instance) {
			best = lit
			found = true
		}
	}
	return best, found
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
