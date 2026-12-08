package ipc

// ClockInfo describes a base station's decoded real-time clock reply.
type ClockInfo struct {
	DeviceID  uint16 `json:"deviceId"`
	Device    string `json:"device"`
	PID       uint16 `json:"pid"`
	Address   byte   `json:"address"`
	Time      string `json:"time"`
	DayOfWeek int    `json:"dayOfWeek"`
	Weekday   string `json:"weekday"`
}

// ClockSyncResult records the verified before, written, and read-back clock values.
type ClockSyncResult struct {
	DeviceID     uint16    `json:"deviceId"`
	Device       string    `json:"device"`
	PID          uint16    `json:"pid"`
	Address      byte      `json:"address"`
	Before       ClockInfo `json:"before"`
	Target       string    `json:"target"`
	After        ClockInfo `json:"after"`
	DeltaSeconds int64     `json:"deltaSeconds"`
	Verified     bool      `json:"verified"`
}

// ClockAPI is an optional service interface for base station clock reads and sync.
type ClockAPI interface {
	GetDeviceClock(id *uint16) (ClockInfo, error)
	SyncDeviceClock(id *uint16) (ClockSyncResult, error)
}

func dispatchClockRead(req Request, api API) Response {
	var params struct {
		ID *uint16 `json:"id,omitempty"`
	}
	if err := decodeParams(req.Params, &params); err != nil {
		return ErrorResponse(req.ID, ErrCodeInvalidP, "device.clock accepts an optional numeric id")
	}
	clockAPI, ok := api.(ClockAPI)
	if !ok {
		return ErrorResponse(req.ID, ErrCodeMethodNF, "device clock reads are unavailable in this service")
	}
	info, err := clockAPI.GetDeviceClock(params.ID)
	if err != nil {
		return ErrorResponse(req.ID, ErrCodeInternal, err.Error())
	}
	return SuccessResponse(req.ID, info)
}

func dispatchClockSync(req Request, api API) Response {
	var params struct {
		ID *uint16 `json:"id,omitempty"`
	}
	if err := decodeParams(req.Params, &params); err != nil {
		return ErrorResponse(req.ID, ErrCodeInvalidP, "device.sync_clock accepts an optional numeric id")
	}
	clockAPI, ok := api.(ClockAPI)
	if !ok {
		return ErrorResponse(req.ID, ErrCodeMethodNF, "device clock sync is unavailable in this service")
	}
	result, err := clockAPI.SyncDeviceClock(params.ID)
	if err != nil {
		return ErrorResponse(req.ID, ErrCodeInternal, err.Error())
	}
	return SuccessResponse(req.ID, result)
}
