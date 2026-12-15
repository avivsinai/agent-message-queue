//go:build !darwin

package passkey

func platformStore(string) Store { return unsupportedStore{} }
