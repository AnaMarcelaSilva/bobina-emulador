package impressora

import (
	"errors"
	"strings"
	"syscall"
)

// ehEnderecoEmUso reconhece o "porta ocupada" também no Windows, onde o erro
// vem como WSAEADDRINUSE (10048) e não como o EADDRINUSE do Linux.
func ehEnderecoEmUso(err error) bool {
	var errno syscall.Errno
	if errors.As(err, &errno) && uint(errno) == 10048 {
		return true
	}
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "address already in use") || strings.Contains(m, "only one usage of each socket address")
}
