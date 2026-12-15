package webserver

var (
	ErrInvalidBody = errInvalidBody
	ErrInvalidJSON = errInvalidJSON
)

// ClientErrors returns the errors errorAnswer maps to a 4xx status.
func ClientErrors() (errs []error) {
	for _, ce := range clientErrors {
		errs = append(errs, ce.err)
	}
	return
}
