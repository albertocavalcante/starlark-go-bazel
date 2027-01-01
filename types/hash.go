package types

import "hash/maphash"

var hashSeed = maphash.MakeSeed()

// addressHash is a hash for a value that is only equal to itself.
func addressHash[T any](value *T) uint32 {
	return uint32(maphash.Comparable(hashSeed, value)) //nolint:gosec // G115: any 32 bits will do.
}
