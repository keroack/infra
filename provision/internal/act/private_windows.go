package act

import "errors"

// narrow has no Windows form: jobs share no host path there.
func narrow(string) error { return errors.ErrUnsupported }
