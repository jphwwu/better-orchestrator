//go:build !darwin

package keychain

// unavailableBackend stands in for the Keychain on a platform without one.
type unavailableBackend struct{}

// NewBackend returns a backend that reports ErrUnavailable.
func NewBackend() Backend { return unavailableBackend{} }

func (unavailableBackend) Find(string, string) ([]byte, error) { return nil, ErrUnavailable }
func (unavailableBackend) Store(string, string, []byte) error  { return ErrUnavailable }
func (unavailableBackend) Delete(string, string) error         { return ErrUnavailable }
