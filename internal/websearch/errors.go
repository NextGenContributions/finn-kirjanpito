package websearch

import "fmt"

// Error is a safe, typed failure suitable for returning from an agent tool.
type Error struct {
	Code string
	Hint string
	Err  error
}

func (e *Error) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s: %v", e.Code, e.Err)
	}
	return e.Code
}

func (e *Error) Unwrap() error { return e.Err }

func failure(code, hint string, err error) error {
	return &Error{Code: code, Hint: hint, Err: err}
}
