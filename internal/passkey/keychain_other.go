//go:build !darwin

package passkey

import "context"

type unsupportedStore struct{}

func platformStore() Store { return unsupportedStore{} }

func (unsupportedStore) Load(context.Context) (Metadata, error) { return Metadata{}, ErrUnsupported }
func (unsupportedStore) Save(context.Context, Metadata) error   { return ErrUnsupported }
func (unsupportedStore) Delete(context.Context) error           { return ErrUnsupported }
