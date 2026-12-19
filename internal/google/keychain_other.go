//go:build !(darwin && cgo)

package google

import "errors"

// Linux and Windows storage is undecided (meta-me.uk
// specs/google-oauth-verification-guide.md §14.5), so they stay on the server route.
var errUnsupported = errors.New("keeping Google access on this machine needs a signed macOS mm")

type noStore struct{}

func newStore() store                      { return noStore{} }
func (noStore) set(string, []byte) error   { return errUnsupported }
func (noStore) get(string) ([]byte, error) { return nil, errUnsupported }
func (noStore) delete(string) error        { return errUnsupported }
func checkSigned() error                   { return errUnsupported }
