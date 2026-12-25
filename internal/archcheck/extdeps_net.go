package archcheck

import (
	"fmt"
	"go/ast"
	"go/token"
	"path"
	"strconv"
	"strings"
)

var (
	extNetSymbols = map[string]bool{
		"Dial":            true,
		"DialTimeout":     true,
		"DialIP":          true,
		"DialTCP":         true,
		"DialUDP":         true,
		"DialUnix":        true,
		"Dialer":          true,
		"Listen":          true,
		"ListenPacket":    true,
		"ListenTCP":       true,
		"ListenUDP":       true,
		"ListenIP":        true,
		"ListenUnix":      true,
		"ListenConfig":    true,
		"Resolver":        true,
		"DefaultResolver": true,
		"LookupHost":      true,
		"LookupIP":        true,
		"LookupAddr":      true,
		"LookupCNAME":     true,
		"LookupMX":        true,
		"LookupNS":        true,
		"LookupPort":      true,
		"LookupSRV":       true,
		"LookupTXT":       true,
		"Conn":            true,
		"PacketConn":      true,
		"Listener":        true,
		"TCPConn":         true,
		"UDPConn":         true,
		"IPConn":          true,
		"UnixConn":        true,
		"TCPListener":     true,
		"UnixListener":    true,
	}
	extHTTPSymbols = map[string]bool{
		"Client":                true,
		"DefaultClient":         true,
		"Transport":             true,
		"DefaultTransport":      true,
		"RoundTripper":          true,
		"Get":                   true,
		"Head":                  true,
		"Post":                  true,
		"PostForm":              true,
		"NewRequest":            true,
		"NewRequestWithContext": true,
		"ReadRequest":           true,
		"ReadResponse":          true,
		"Server":                true,
		"ListenAndServe":        true,
		"ListenAndServeTLS":     true,
		"Serve":                 true,
		"ServeTLS":              true,
		"ProxyURL":              true,
		"ProxyFromEnvironment":  true,
	}
)

func analyzeExternalPkgNet(pkgPath string, files []*ast.File, extUsesNet map[string]bool) {
	if pkgPath == "golang.org/x/sys/unix" {
		return
	}
	for _, f := range files {
		if fileUsesNet(f, extUsesNet) {
			extUsesNet[pkgPath] = true
			return
		}
	}
}

type extNetAliases struct {
	net     map[string]bool
	syscall map[string]bool
	http    map[string]bool
	netDot  bool
	sysDot  bool
	httpDot bool
}

func (a extNetAliases) hasAny() bool {
	return len(a.net) > 0 || len(a.syscall) > 0 || len(a.http) > 0 || a.netDot || a.sysDot || a.httpDot
}

func fileUsesNet(f *ast.File, extUsesNet map[string]bool) bool {
	aliases := extNetAliases{
		net:     make(map[string]bool),
		syscall: make(map[string]bool),
		http:    make(map[string]bool),
	}
	for _, impSpec := range f.Imports {
		impPath, err := strconv.Unquote(impSpec.Path.Value)
		if err != nil {
			continue
		}
		if isDirectNetTransportImport(impPath) || (impPath != "golang.org/x/sys/unix" && extUsesNet[impPath]) {
			return true
		}
		recordNetAlias(impSpec, impPath, &aliases)
	}
	if !aliases.hasAny() {
		return false
	}
	return astUsesNetSymbol(f, aliases)
}

func isDirectNetTransportImport(impPath string) bool {
	return strings.HasPrefix(impPath, "net/http/") ||
		impPath == "crypto/tls" ||
		isRPCOrSMTPImport(impPath)
}

func recordNetAlias(impSpec *ast.ImportSpec, impPath string, aliases *extNetAliases) {
	if impPath != "net" && impPath != "syscall" && impPath != "net/http" {
		return
	}
	local := path.Base(impPath)
	if impSpec.Name != nil {
		local = impSpec.Name.Name
	}
	if local == "_" {
		return
	}
	switch impPath {
	case "net":
		recordPkgAlias(local, aliases.net, &aliases.netDot)
	case "syscall":
		recordPkgAlias(local, aliases.syscall, &aliases.sysDot)
	case "net/http":
		recordPkgAlias(local, aliases.http, &aliases.httpDot)
	}
}

func recordPkgAlias(local string, names map[string]bool, dot *bool) {
	if local == "." {
		*dot = true
		return
	}
	names[local] = true
}

func astUsesNetSymbol(f *ast.File, aliases extNetAliases) bool {
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		if found {
			return false
		}
		switch x := n.(type) {
		case *ast.SelectorExpr:
			if selectorUsesNet(x, aliases) {
				found = true
				return false
			}
		case *ast.Ident:
			if (aliases.netDot && extNetSymbols[x.Name]) || (aliases.sysDot && syscallNetCalls[x.Name]) || (aliases.httpDot && extHTTPSymbols[x.Name]) {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

func selectorUsesNet(x *ast.SelectorExpr, aliases extNetAliases) bool {
	id, ok := x.X.(*ast.Ident)
	if !ok || x.Sel == nil {
		return false
	}
	return (aliases.net[id.Name] && extNetSymbols[x.Sel.Name]) ||
		(aliases.syscall[id.Name] && syscallNetCalls[x.Sel.Name]) ||
		(aliases.http[id.Name] && extHTTPSymbols[x.Sel.Name])
}

func hasNetReadEff(policy *Policy, mod string) bool {
	eff := policy.AllowedEff[mod]
	return eff["market_net"] || eff["exec_net"]
}

func checkUnitBlankExtNetImports(fset *token.FileSet, u *pkgUnit, policy *Policy, extUsesNet map[string]bool) []Violation {
	if hasNetReadEff(policy, u.modName) {
		return nil
	}
	buildSet := make(map[*ast.File]bool, len(u.files))
	for _, f := range u.files {
		buildSet[f] = true
	}
	var out []Violation
	for idx, f := range u.allFiles {
		isBuild := buildSet[f]
		for _, impSpec := range f.Imports {
			impPath, err := strconv.Unquote(impSpec.Path.Value)
			if err != nil || !extUsesNet[impPath] {
				continue
			}
			isBlank := impSpec.Name != nil && impSpec.Name.Name == "_"
			if isBuild && !isBlank {
				continue
			}
			out = append(out, Violation{
				File: u.allPaths[idx],
				Line: fset.Position(impSpec.Pos()).Line,
				Rule: "effect_market_net",
				Msg:  fmt.Sprintf("module %s is not allowed market_net effect (%s)", u.modName, impPath),
			})
		}
	}
	return out
}
