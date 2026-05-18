// Package mocks provides hand-written test doubles for every repository
// interface in domain. They follow a uniform pattern: each mock struct has
// one function field per interface method (`<Method>Fn`). When the field is
// nil, the method returns the zero value; otherwise the field is invoked.
// Tests set only the fields they care about, keeping setup minimal.
//
// A compile-time assertion (`var _ domain.XxxRepository = (*XxxRepository)(nil)`)
// guards each mock against drift if the interface evolves.
//
// These mocks are intentionally not generated. Hand-written keeps the
// dependency tree small and lets tests reach into closures for call
// counting and ordering checks without an extra mocking framework.
package mocks
