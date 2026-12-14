//go:build !darwin

package passkey

func platformStore() Store { return unsupportedStore{} }
