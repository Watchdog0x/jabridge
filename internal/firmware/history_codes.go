package firmware

type codedHistoryError struct {
	code  string
	cause error
}

func (e *codedHistoryError) Error() string       { return e.cause.Error() }
func (e *codedHistoryError) Unwrap() error       { return e.cause }
func (e *codedHistoryError) HistoryCode() string { return e.code }

// firmwareHistoryError attaches a privacy-safe history error code to err
// without altering its user-facing error text or unwrap chain.
func firmwareHistoryError(code string, err error) error {
	if err == nil || code == "" {
		return err
	}
	return &codedHistoryError{code: code, cause: err}
}
