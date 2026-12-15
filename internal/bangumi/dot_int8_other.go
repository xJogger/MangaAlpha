//go:build !amd64

package bangumi

// Non-amd64 architectures use the portable pure-Go 8-way unrolled DotInt8Scalar kernel.
