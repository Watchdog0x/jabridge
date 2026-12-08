package ipc

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

type clockMockAPI struct {
	mockAPI
	readCalls  int
	syncCalls  int
	lastReadID *uint16
	lastSyncID *uint16
	readErr    error
	syncErr    error
}

func (c *clockMockAPI) GetDeviceClock(id *uint16) (ClockInfo, error) {
	c.readCalls++
	c.lastReadID = id
	if c.readErr != nil {
		return ClockInfo{}, c.readErr
	}
	devID := uint16(0)
	if id != nil {
		devID = *id
	}
	return ClockInfo{
		DeviceID:  devID,
		Device:    "Jabra Engage 75 SE",
		PID:       0x1142,
		Address:   3,
		Time:      "2026-12-08 23:45:10",
		DayOfWeek: 2,
		Weekday:   "Tuesday",
	}, nil
}

func (c *clockMockAPI) SyncDeviceClock(id *uint16) (ClockSyncResult, error) {
	c.syncCalls++
	c.lastSyncID = id
	if c.syncErr != nil {
		return ClockSyncResult{}, c.syncErr
	}
	devID := uint16(0)
	if id != nil {
		devID = *id
	}
	before := ClockInfo{
		DeviceID:  devID,
		Device:    "Jabra Engage 75 SE",
		PID:       0x1142,
		Address:   3,
		Time:      "2026-12-08 23:40:00",
		DayOfWeek: 2,
		Weekday:   "Tuesday",
	}
	after := ClockInfo{
		DeviceID:  devID,
		Device:    "Jabra Engage 75 SE",
		PID:       0x1142,
		Address:   3,
		Time:      "2026-12-08 23:45:10",
		DayOfWeek: 2,
		Weekday:   "Tuesday",
	}
	return ClockSyncResult{
		DeviceID:     devID,
		Device:       "Jabra Engage 75 SE",
		PID:          0x1142,
		Address:      3,
		Before:       before,
		Target:       "2026-12-08 23:45:10",
		After:        after,
		DeltaSeconds: 0,
		Verified:     true,
	}, nil
}

func TestClockCapabilitiesAdvertiseOnlyWhenImplemented(t *testing.T) {
	base := serviceCapabilities(&mockAPI{})
	if slices.Contains(base.Reads, "device.clock") || slices.Contains(base.Changes, "device.sync_clock") {
		t.Fatalf("plain API unexpectedly advertised clock capabilities: %+v", base)
	}
	withClock := serviceCapabilities(&clockMockAPI{})
	if !slices.Contains(withClock.Reads, "device.clock") || !slices.Contains(withClock.Changes, "device.sync_clock") {
		t.Fatalf("ClockAPI missing from service capabilities: %+v", withClock)
	}
}

func TestClockIPCDispatchValidatesParamsAndUnsupportedService(t *testing.T) {
	for _, method := range []string{"device.clock", "device.sync_clock"} {
		for _, bad := range []string{`{"unknown":true}`, `{"id":-1}`, `{"id":"7"}`, `{"id":7}{}`, `[]`} {
			api := &clockMockAPI{}
			resp := dispatch(Request{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: method, Params: json.RawMessage(bad)}, api)
			if resp.Error == nil || resp.Error.Code != ErrCodeInvalidP || api.readCalls != 0 || api.syncCalls != 0 {
				t.Fatalf("%s accepted invalid params %s: resp=%+v", method, bad, resp)
			}
		}

		resp := dispatch(Request{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: method}, &mockAPI{})
		if resp.Error == nil || resp.Error.Code != ErrCodeMethodNF {
			t.Fatalf("%s succeeded on unsupported API: %+v", method, resp)
		}
	}

	// Empty, null, {}, and explicit id all succeed cleanly.
	for _, params := range []json.RawMessage{nil, json.RawMessage(`null`), json.RawMessage(`{}`), json.RawMessage(`{"id":7}`)} {
		api := &clockMockAPI{}
		readResp := dispatch(Request{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: "device.clock", Params: params}, api)
		if readResp.Error != nil || api.readCalls != 1 || api.syncCalls != 0 {
			t.Fatalf("device.clock(%s) failed: %+v", string(params), readResp)
		}
		if string(params) == `{"id":7}` && (api.lastReadID == nil || *api.lastReadID != 7) {
			t.Fatalf("device.clock lost id=7: %v", api.lastReadID)
		}

		syncResp := dispatch(Request{JSONRPC: "2.0", ID: json.RawMessage("2"), Method: "device.sync_clock", Params: params}, api)
		if syncResp.Error != nil || api.syncCalls != 1 {
			t.Fatalf("device.sync_clock(%s) failed: %+v", string(params), syncResp)
		}
		if string(params) == `{"id":7}` && (api.lastSyncID == nil || *api.lastSyncID != 7) {
			t.Fatalf("device.sync_clock lost id=7: %v", api.lastSyncID)
		}
	}

	// Internal errors surface as ErrCodeInternal.
	failing := &clockMockAPI{readErr: errors.New("read failed"), syncErr: errors.New("sync failed")}
	if resp := dispatch(Request{JSONRPC: "2.0", ID: json.RawMessage("3"), Method: "device.clock"}, failing); resp.Error == nil || resp.Error.Code != ErrCodeInternal {
		t.Fatalf("expected ErrCodeInternal for read error, got %+v", resp)
	}
	if resp := dispatch(Request{JSONRPC: "2.0", ID: json.RawMessage("4"), Method: "device.sync_clock"}, failing); resp.Error == nil || resp.Error.Code != ErrCodeInternal {
		t.Fatalf("expected ErrCodeInternal for sync error, got %+v", resp)
	}
}
