//go:build !unix

package webgateway

import "errors"

func lockTokens(string) (func(), error) {
	return nil, errors.New("web tokens need a Unix host")
}
