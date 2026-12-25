//go:build darwin

package execution

import (
	"fmt"
	"net"
	"os"

	"golang.org/x/sys/unix"
)

func verifyUnixPeerUID(conn *net.UnixConn) error {
	rawConn, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var cred *unix.Xucred
	var optErr error
	if err := rawConn.Control(func(fd uintptr) {
		cred, optErr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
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
