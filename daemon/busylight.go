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

// BusylightTargetResolver is optionally implemented by senders that determine
// hardware-eligible busylight targets (filtering out devices without a usable
// management transport such as Bluetooth-only headsets without hidraw).
type BusylightTargetResolver interface {
	ResolveBusylightTargets() (active BusylightTarget, hasActive bool, reachable map[BusylightTarget]bool)
}

// BusylightOptions customizes timing hooks for deterministic testing.
type BusylightOptions struct {
	Holdoff   time.Duration
	Now       func() time.Time
	AfterFunc func(time.Duration, func()) *time.Timer
}

type busylightRetryState struct {
	failures    int
	nextRetryAt time.Time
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
	untargetedLit  bool // true if an untargeted SetBusylight(true) succeeded before target binding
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
	staleRetries   map[BusylightTarget]busylightRetryState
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
		mode:         BusylightAuto,
		sender:       sender,
		holdoff:      opts.Holdoff,
		now:          nowFn,
		afterFunc:    afterFn,
		litTargets:   make(map[BusylightTarget]bool),
		staleRetries: make(map[BusylightTarget]busylightRetryState),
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
	sameGen := c.targetGen == writeGen
	c.mode = mode
	c.cancelHoldoffLocked()
	if needWrite {
		c.recordWriteSuccessLocked(writeTarget, writeHasTarget, writeGen, targetOn)
	}
	if sameGen {
		if !c.hasTargetTrack || c.hasTarget {
			c.detached = false
		}
		c.resetRetryLocked()
	}
	c.desiredOn = desiredForMode(c.mode, c.callState.InCall)
	now := c.now()
	needsReconcile := c.activeDueLocked(now) || c.staleDueLocked(now)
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

// RetryDue returns true when active target sync or stale target cleanup is due
// and its respective retry backoff deadline has elapsed.
func (c *BusylightController) RetryDue() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return false
	}
	now := c.now()
	return c.activeDueLocked(now) || c.staleDueLocked(now)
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
		if c.detached || (c.hasTargetTrack && !c.hasTarget) {
			return c.staleDueLocked(c.now())
		}
		return !c.lightOn || c.syncDirty || (c.inFlight && !c.inFlightWant)
	}

	effectivelyOff := !c.lightOn || (c.inFlight && !c.inFlightWant)
	if effectivelyOff {
		c.cancelHoldoffLocked()
		c.desiredOn = false
		c.syncDirty = false
		c.resetRetryLocked()
		return c.staleDueLocked(c.now())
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
// device set without doing HID I/O. When reattach is true (effective target
// attached, replaced, or selected), retry backoff resets and desired ON is
// marked dirty so the newly attached/selected device is illuminated immediately
// while any previously lit reachable device is turned off.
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

	wasHasTarget := c.hasTarget
	prevStale := c.staleLitTargetsLocked()

	c.hasTargetTrack = true
	nextReachable := make(map[BusylightTarget]bool, len(reachable)+1)
	for target, ok := range reachable {
		if ok {
			nextReachable[target] = true
		}
	}
	if hasActive {
		nextReachable[active] = true
	}
	c.reachable = nextReachable

	for lit := range c.litTargets {
		if !c.reachable[lit] {
			delete(c.litTargets, lit)
			delete(c.staleRetries, lit)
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
		c.pruneStaleRetriesLocked(c.staleLitTargetsLocked())
		return false
	}

	preservedUntargeted := false
	if targetChanged {
		if !wasHasTarget && c.untargetedLit {
			// Preserve an untargeted ON write that happened before an active target
			// was bound, syncing it onto the newly discovered target without a 2s delay.
			preservedUntargeted = true
			c.lightOn = true
			if _, targeted := c.targetedSender(); targeted {
				c.litTargets[active] = true
			}
			if c.desiredOn {
				c.syncDirty = true
			}
			c.resetRetryLocked()
		} else {
			c.syncDirty = false
			if _, targeted := c.targetedSender(); targeted {
				c.lightOn = c.litTargets[active]
			} else {
				c.lightOn = false
			}
			wantOn := c.desiredOn || (c.inFlight && c.inFlightWant)
			if wasHasTarget && !reattach && wantOn && !c.lightOn {
				// A headset detached leaving a fallback target already present:
				// avoid hammering it on the detach tick; retry after normal backoff.
				c.nextRetryAt = c.now().Add(busylightRetryBackoffs[0])
			}
		}
	}

	if reattach {
		c.resetRetryLocked()
		if c.desiredOn {
			c.syncDirty = true
		}
	}

	currStale := c.staleLitTargetsLocked()
	c.pruneStaleRetriesLocked(currStale)
	staleSetChanged := !sameBusylightTargets(prevStale, currStale)

	now := c.now()
	if (reattach || targetChanged || staleSetChanged) && c.staleDueLocked(now) {
		return true
	}
	return (reattach || preservedUntargeted) && c.activeDueLocked(now)
}

// Sync reconciles hardware with desired state and cleans up stale lit targets
// when their respective retry backoffs have elapsed. Fast path acquires only mu.
func (c *BusylightController) Sync() {
	c.mu.Lock()
	now := c.now()
	if c.closed || (!c.activeDueLocked(now) && !c.staleDueLocked(now)) {
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()

	c.ioMu.Lock()
	defer c.ioMu.Unlock()

	c.mu.Lock()
	now = c.now()
	if c.closed || (!c.activeDueLocked(now) && !c.staleDueLocked(now)) {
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
	if !c.hasTargetTrack || c.hasTarget {
		c.detached = false
	}
	c.resetRetryLocked()
	c.resetStaleRetryLocked()
	if c.desiredOn {
		c.syncDirty = true
	}
	now := c.now()
	needWrite := c.activeDueLocked(now) || c.staleDueLocked(now)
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
	c.hasTarget = false
	c.currentTarget = BusylightTarget{}
	c.reachable = nil
	c.lightOn = false
	c.syncDirty = false
	c.untargetedLit = false
	clear(c.litTargets)
	c.resetStaleRetryLocked()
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
	c.resetStaleRetryLocked()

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
	shouldUntargetedOff := (!targeted && c.lightOn) || (targeted && len(targetsToClear) == 0 && (c.untargetedLit || c.lightOn))
	c.mu.Unlock()

	allCleared := true
	if targeted && len(targetsToClear) > 0 {
		ts, _ := c.targetedSender()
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
	}
	if shouldUntargetedOff {
		var err error
		if c.sender != nil {
			err = c.sender.SetBusylight(false)
		}
		if err != nil {
			allCleared = false
			fmt.Fprintf(os.Stderr, "[busylight] shutdown off error: %v\n", err)
		} else {
			c.mu.Lock()
			c.untargetedLit = false
			c.mu.Unlock()
		}
	}
	if allCleared {
		c.mu.Lock()
		c.lightOn = false
		c.untargetedLit = false
		c.mu.Unlock()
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
	now := c.now()
	needWrite := c.activeDueLocked(now) || c.staleDueLocked(now)
	c.mu.Unlock()

	if needWrite {
		_ = c.applyBestEffortLocked()
	}
}

func (c *BusylightController) applyBestEffortLocked() error {
	var lastErr error
	for range maxBusylightReconcileSteps {
		c.mu.Lock()
		if c.closed {
			c.mu.Unlock()
			return lastErr
		}
		now := c.now()

		// Try stale target cleanup when its per-target backoff permits.
		// A failing stale headset backs off independently without starving
		// other stale targets or active target sync, and never toggles inFlight
		// (which tracks only active target writes for call-end holdoff logic).
		if stale, ok := c.nextStaleLitTargetLocked(now); ok {
			c.mu.Unlock()

			ts, _ := c.targetedSender()
			err := ts.SetBusylightTarget(stale, false)

			c.mu.Lock()
			if err != nil {
				lastErr = err
				c.recordStaleFailureLocked(stale, c.now())
				c.mu.Unlock()
				fmt.Fprintf(os.Stderr, "[busylight] GNP error: %v\n", err)
				continue
			}
			delete(c.litTargets, stale)
			delete(c.staleRetries, stale)
			if c.hasTarget && stale == c.currentTarget {
				c.lightOn = false
			}
			c.mu.Unlock()
			continue
		}

		if !c.activeDueLocked(now) {
			c.mu.Unlock()
			return lastErr
		}
		want := c.desiredOn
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
		sameGen := c.targetGen == writeGen
		if err != nil {
			if !sameGen {
				// Stale generation write failed after target changed; do not
				// penalize the new active target's retry schedule.
				lastErr = err
				c.mu.Unlock()
				fmt.Fprintf(os.Stderr, "[busylight] GNP error: %v\n", err)
				continue
			}
			// Never corrupt confirmed lightOn on a failed forced write; syncDirty
			// stays set (or lightOn != desiredOn) so retries and OFF still run.
			c.recordFailureLocked(c.now())
			c.mu.Unlock()
			fmt.Fprintf(os.Stderr, "[busylight] GNP error: %v\n", err)
			return err
		}

		c.recordWriteSuccessLocked(writeTarget, writeHasTarget, writeGen, want)
		logAuto := false
		if sameGen {
			c.resetRetryLocked()
			logAuto = mode == BusylightAuto
		}
		after := c.now()
		done := c.closed || (!c.activeDueLocked(after) && !c.staleDueLocked(after))
		c.mu.Unlock()
		if logAuto {
			if want {
				fmt.Fprintf(os.Stderr, "[busylight] auto ON — call from %s\n", inCallApp)
			} else {
				fmt.Fprintln(os.Stderr, "[busylight] auto OFF — call ended")
			}
		}
		if done {
			return lastErr
		}
	}
	return lastErr
}

func (c *BusylightController) recordWriteSuccessLocked(
	writeTarget BusylightTarget,
	writeHasTarget bool,
	writeGen uint64,
	want bool,
) {
	_, targeted := c.targetedSender()
	usedTargeted := targeted && writeHasTarget
	if usedTargeted {
		if want {
			if !c.detached && (!c.hasTargetTrack || c.reachable[writeTarget]) {
				c.litTargets[writeTarget] = true
			}
		} else {
			delete(c.litTargets, writeTarget)
			delete(c.staleRetries, writeTarget)
		}
		c.untargetedLit = false
	} else if c.targetGen == writeGen {
		c.untargetedLit = want
	} else if !c.detached {
		if want {
			c.untargetedLit = true
			if c.hasTarget {
				c.lightOn = true
				c.syncDirty = true
				if targeted && (!c.hasTargetTrack || c.reachable[c.currentTarget]) {
					c.litTargets[c.currentTarget] = true
				}
			}
		} else {
			c.untargetedLit = false
		}
	}
	if c.targetGen == writeGen {
		c.lightOn = want
		c.syncDirty = false
		return
	}
	// If the write completed for what is still the reachable current target
	// after a targetGen bump, keep lightOn consistent with litTargets so OFF
	// and Shutdown can never lose track of a physically illuminated LED.
	if !c.detached && usedTargeted && c.hasTarget && writeTarget == c.currentTarget && (!c.hasTargetTrack || c.reachable[writeTarget]) {
		c.lightOn = want
	}
}

func (c *BusylightController) needsActiveWorkLocked() bool {
	return c.lightOn != c.desiredOn || c.syncDirty
}

func (c *BusylightController) activeDueLocked(now time.Time) bool {
	if !c.needsActiveWorkLocked() {
		return false
	}
	if c.detached || (c.hasTargetTrack && !c.hasTarget) {
		return false
	}
	return !now.Before(c.nextRetryAt)
}

func (c *BusylightController) staleDueLocked(now time.Time) bool {
	_, ok := c.nextStaleLitTargetLocked(now)
	return ok
}

func (c *BusylightController) staleLitTargetsLocked() []BusylightTarget {
	if _, targeted := c.targetedSender(); !targeted || len(c.litTargets) == 0 {
		return nil
	}
	var out []BusylightTarget
	for lit := range c.litTargets {
		if c.hasTarget && lit == c.currentTarget {
			continue
		}
		if c.hasTargetTrack && !c.reachable[lit] {
			continue
		}
		out = append(out, lit)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ID != out[j].ID {
			return out[i].ID < out[j].ID
		}
		return out[i].Instance < out[j].Instance
	})
	return out
}

func (c *BusylightController) nextStaleLitTargetLocked(now time.Time) (BusylightTarget, bool) {
	for _, target := range c.staleLitTargetsLocked() {
		if state, ok := c.staleRetries[target]; !ok || !now.Before(state.nextRetryAt) {
			return target, true
		}
	}
	return BusylightTarget{}, false
}

func (c *BusylightController) pruneStaleRetriesLocked(currStale []BusylightTarget) {
	if len(c.staleRetries) == 0 {
		return
	}
	keep := make(map[BusylightTarget]bool, len(currStale))
	for _, target := range currStale {
		keep[target] = true
	}
	for target := range c.staleRetries {
		if !keep[target] {
			delete(c.staleRetries, target)
		}
	}
}

func sameBusylightTargets(a, b []BusylightTarget) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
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

func (c *BusylightController) resetStaleRetryLocked() {
	clear(c.staleRetries)
}

func (c *BusylightController) recordStaleFailureLocked(target BusylightTarget, now time.Time) {
	state := c.staleRetries[target]
	idx := state.failures
	if idx >= len(busylightRetryBackoffs) {
		idx = len(busylightRetryBackoffs) - 1
	}
	state.failures++
	state.nextRetryAt = now.Add(busylightRetryBackoffs[idx])
	c.staleRetries[target] = state
}
