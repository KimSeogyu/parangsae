package archcheck

import "strings"

func isRPCOrSMTPImport(impPath string) bool {
	return impPath == "net/rpc" ||
		strings.HasPrefix(impPath, "net/rpc/") ||
		impPath == "net/smtp"
}

func isNetImport(impPath string) bool {
	return impPath == "net" ||
		impPath == "crypto/tls" ||
		impPath == "net/http" ||
		strings.HasPrefix(impPath, "net/http/") ||
		isRPCOrSMTPImport(impPath)
}

func isProcessImport(impPath string) bool {
	return impPath == "os/exec" ||
		strings.HasPrefix(impPath, "os/exec/") ||
		impPath == "plugin"
}

func isEnvImport(impPath string) bool {
	return impPath == "os/user" ||
		strings.HasPrefix(impPath, "os/user/")
}

func isTxSignImport(impPath string) bool {
	if txSignPkgs[impPath] {
		return true
	}
	return strings.HasPrefix(impPath, "github.com/decred/dcrd/dcrec/secp256k1/v4/") ||
		strings.HasPrefix(impPath, "golang.org/x/crypto/sha3/")
}

var (
	localIPCAllowedNetSymbols = map[string]bool{
		"UnixAddr":        true,
		"UnixConn":        true,
		"UnixListener":    true,
		"ErrClosed":       true,
		"ListenUnix":      true,
		"DialUnix":        true,
		"ResolveUnixAddr": true,
	}
	localIPCAllowedUnixSymbols = map[string]bool{
		"GetsockoptXucred": true,
		"Xucred":           true,
		"SOL_LOCAL":        true,
		"LOCAL_PEERCRED":   true,
	}
	txSignPkgs = map[string]bool{
		"crypto/ecdsa":    true,
		"crypto/elliptic": true,
		"github.com/decred/dcrd/dcrec/secp256k1/v4": true,
		"golang.org/x/crypto/sha3":                  true,
	}
	syscallNetCalls = map[string]bool{
		"Socket":        true,
		"Socketpair":    true,
		"Connect":       true,
		"Bind":          true,
		"Listen":        true,
		"Accept":        true,
		"Accept4":       true,
		"Sendto":        true,
		"SendtoInet4":   true,
		"SendtoInet6":   true,
		"Sendmsg":       true,
		"SendmsgN":      true,
		"Recvfrom":      true,
		"RecvfromInet4": true,
		"RecvfromInet6": true,
		"Recvmsg":       true,
	}
	osProcessCalls = map[string]bool{
		"StartProcess": true,
		"FindProcess":  true,
	}
	syscallProcessCalls = map[string]bool{
		"ForkExec":     true,
		"Exec":         true,
		"StartProcess": true,
		"Syscall":      true,
		"Syscall6":     true,
		"RawSyscall":   true,
		"RawSyscall6":  true,
	}
	osEnvCalls = map[string]bool{
		"Getenv":        true,
		"LookupEnv":     true,
		"Environ":       true,
		"Setenv":        true,
		"Unsetenv":      true,
		"Clearenv":      true,
		"ExpandEnv":     true,
		"TempDir":       true,
		"UserHomeDir":   true,
		"UserConfigDir": true,
		"UserCacheDir":  true,
	}
	syscallEnvCalls = map[string]bool{
		"Getenv":   true,
		"Setenv":   true,
		"Unsetenv": true,
		"Clearenv": true,
		"Environ":  true,
	}
	osFSWriteCalls = map[string]bool{
		"WriteFile":  true,
		"CopyFS":     true,
		"Create":     true,
		"CreateTemp": true,
		"OpenFile":   true,
		"NewFile":    true,
		"Mkdir":      true,
		"MkdirAll":   true,
		"MkdirTemp":  true,
		"Remove":     true,
		"RemoveAll":  true,
		"Rename":     true,
		"Truncate":   true,
		"Symlink":    true,
		"Link":       true,
		"Chmod":      true,
		"Chown":      true,
		"Lchown":     true,
		"Chtimes":    true,
		"OpenRoot":   true,
	}
	syscallFSWriteCalls = map[string]bool{
		"Open":      true,
		"Creat":     true,
		"Mkfifo":    true,
		"Mknod":     true,
		"Unlink":    true,
		"Unlinkat":  true,
		"Rename":    true,
		"Renameat":  true,
		"Mkdir":     true,
		"Mkdirat":   true,
		"Rmdir":     true,
		"Truncate":  true,
		"Ftruncate": true,
		"Chmod":     true,
		"Fchmod":    true,
		"Chown":     true,
		"Fchown":    true,
		"Lchown":    true,
		"Link":      true,
		"Symlink":   true,
		"Flock":     true,
		"Write":     true,
		"Pwrite":    true,
	}
	netDialCalls = map[string]bool{
		"Dial":        true,
		"DialTimeout": true,
		"DialIP":      true,
		"DialTCP":     true,
		"DialUDP":     true,
		"DialUnix":    true,
	}
	osFileFSWriteMethods = map[string]bool{
		"Chmod":       true,
		"Chown":       true,
		"ReadFrom":    true,
		"Truncate":    true,
		"Write":       true,
		"WriteAt":     true,
		"WriteString": true,
		"Sync":        true,
	}
	osRootFSWriteMethods = map[string]bool{
		"Chmod":     true,
		"Chown":     true,
		"Chtimes":   true,
		"Create":    true,
		"Lchown":    true,
		"Link":      true,
		"Mkdir":     true,
		"MkdirAll":  true,
		"OpenFile":  true,
		"OpenRoot":  true,
		"Remove":    true,
		"RemoveAll": true,
		"Rename":    true,
		"Symlink":   true,
		"WriteFile": true,
	}
	httpTransportDialFields = map[string]bool{
		"Dial":           true,
		"DialContext":    true,
		"DialTLS":        true,
		"DialTLSContext": true,
	}
	tlsDialCalls = map[string]bool{
		"Dial":           true,
		"DialWithDialer": true,
		"Client":         true,
	}
	syscallDialSendCalls = map[string]bool{
		"Connect":     true,
		"Sendto":      true,
		"SendtoInet4": true,
		"SendtoInet6": true,
		"Sendmsg":     true,
		"SendmsgN":    true,
	}
	holdoutEngineSymbols = map[string]bool{
		"HoldoutUnlockToken":    true,
		"HoldoutSession":        true,
		"NewHoldoutUnlockToken": true,
		"AuthorizeHoldout":      true,
	}
	holdoutRunConfigFields = map[string]bool{
		"AllowHoldout":   true,
		"UnlockToken":    true,
		"HoldoutSession": true,
	}
	holdoutRunConfigMethods = map[string]bool{
		"AuthorizeHoldout": true,
	}
)
