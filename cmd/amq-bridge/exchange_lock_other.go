//go:build !unix

package main

func tryExchangeLock(string) (func(), bool, error) {
	return func() {}, true, nil
}
