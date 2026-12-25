//go:build linux

package execution

import (
	"fmt"
	"net"
	"os"
	"syscall"
)

func verifyUnixPeerUID(conn *net.UnixConn) error {
	rawConn, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var cred *syscall.Ucred
	var optErr error
	if err := rawConn.Control(func(fd uintptr) {
		cred, optErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return err
	}
	if optErr != nil {
		return optErr
	}
	wantUID := uint32(os.Getuid())
	if cred == nil || cred.Uid != wantUID {
		return fmt.Errorf("execution: ipc peer uid mismatch")
	}
	return nil
}
