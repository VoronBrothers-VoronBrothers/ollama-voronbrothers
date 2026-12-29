//go:build darwin

package chat

import (
	"C"
	"runtime"
)

func systemDark() bool { return C.dark() != 0 }

var _ = runtime.GOOS
