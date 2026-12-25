package archcheck

import (
	"fmt"
	"go/ast"
	"go/token"
	"strconv"
	"strings"
)

var extNetSymbols = map[string]bool{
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
	netDot  bool
	sysDot  bool
}

func fileUsesNet(f *ast.File, extUsesNet map[string]bool) bool {
	aliases := extNetAliases{
		net:     make(map[string]bool),
		syscall: make(map[string]bool),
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
	if len(aliases.net) == 0 && len(aliases.syscall) == 0 && !aliases.netDot && !aliases.sysDot {
		return false
	}
	return astUsesNetSymbol(f, aliases)
}

func isDirectNetTransportImport(impPath string) bool {
	return impPath == "net/http" ||
		strings.HasPrefix(impPath, "net/http/") ||
		impPath == "crypto/tls" ||
		isRPCOrSMTPImport(impPath)
}

func recordNetAlias(impSpec *ast.ImportSpec, impPath string, aliases *extNetAliases) {
	if impPath != "net" && impPath != "syscall" {
		return
	}
	local := impPath
	if impSpec.Name != nil {
		local = impSpec.Name.Name
	}
	if local == "_" {
		return
	}
	if local == "." {
		if impPath == "net" {
			aliases.netDot = true
		} else {
			aliases.sysDot = true
		}
		return
	}
	if impPath == "net" {
		aliases.net[local] = true
		return
	}
	aliases.syscall[local] = true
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
			if (aliases.netDot && extNetSymbols[x.Name]) || (aliases.sysDot && syscallNetCalls[x.Name]) {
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
	if aliases.net[id.Name] && extNetSymbols[x.Sel.Name] {
		return true
	}
	return aliases.syscall[id.Name] && syscallNetCalls[x.Sel.Name]
}

func hasNetReadEff(policy *Policy, mod string) bool {
	eff := policy.AllowedEff[mod]
	return eff["net"] || eff["market_net"] || eff["exec_net"]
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
				Rule: "effect_net",
				Msg:  fmt.Sprintf("module %s is not allowed net effect (%s)", u.modName, impPath),
			})
		}
	}
	return out
}
