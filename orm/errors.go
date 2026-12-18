package orm

import "errors"

var (
	// ErrNotFound 是 Get 找不到记录时的错误。
	ErrNotFound = errors.New("orm: 记录不存在")
	// ErrMultipleObjects 是 Get 命中多行时的错误。
	ErrMultipleObjects = errors.New("orm: 命中多行")
)
