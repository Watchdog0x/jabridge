package firmware

import (
	"context"
	"errors"
)

// openCSR7HeadsetConnection identifies a single-file protocol-7 headset the
// way the Link 390 is identified: read-only queries at its GNP address, and a
// voice language that may not be readable.
func openCSR7HeadsetConnection(ctx context.Context, device USBDevice) (csrExtendedConnection, error) {
	if !isCSR7HeadsetPID(device.ProductID) {
		return csrExtendedConnection{}, errors.New("not a single-file headset firmware target")
	}
	transport, err := openBoundCSR(device)
	if err != nil {
		return csrExtendedConnection{}, err
	}
	connection, err := identifyCSRConnection(ctx, csrContextHID{transport}, device, transport.reportSize, transport.Close, true)
	if err == nil {
		err = validateCSR7HeadsetConnection(device)(connection)
	}
	if err != nil {
		_ = transport.Close()
		return csrExtendedConnection{}, err
	}
	return connection, nil
}
