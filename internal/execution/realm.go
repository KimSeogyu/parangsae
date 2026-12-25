package execution

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type IPCFlattenRequest struct {
	Cmd             string `json:"cmd"`
	ReduceOnly      bool   `json:"reduce_only"`
	ForceVenueState bool   `json:"force_venue_state,omitempty"`
	MaxSlippageBps  int64  `json:"max_slippage_bps"`
	TimeoutMs       int64  `json:"timeout_ms"`
	RequestID       string `json:"request_id"`
}

type IPCFlattenResponse struct {
	OK                 bool           `json:"ok"`
	FlattenedOrders    int            `json:"flattened_orders"`
	RemainingPositions map[string]int `json:"remaining_positions"`
	Error              string         `json:"error"`
}

func RealmDir(realmRoot string, r spec.Realm) string {
	return filepath.Join(realmRoot, string(r.Env), string(r.VenueID), r.AccountID)
}

func RealmWALDir(realmDir string) string {
	return filepath.Join(realmDir, "wal")
}

func RealmActiveWALPath(realmDir string) string {
	return filepath.Join(RealmWALDir(realmDir), "realm.wal.jsonl")
}

func RealmSnapshotPath(realmDir string) string {
	return filepath.Join(realmDir, "snapshot.json")
}

func RealmLockPath(realmDir string) string {
	return filepath.Join(realmDir, "realm.lock")
}

func RealmSockPath(realmDir string) string {
	return filepath.Join(realmDir, "realm.sock")
}

func HedgeGroupDir(realmRoot string, env spec.Env, groupID string) string {
	return filepath.Join(realmRoot, string(env), "coordinator", groupID)
}

func HedgeGroupWALPath(groupDir string) string {
	return filepath.Join(RealmWALDir(groupDir), "group.wal.jsonl")
}

func HedgeGroupLockPath(groupDir string) string {
	return filepath.Join(groupDir, "coordinator.lock")
}

func HedgeGroupRefPath(realmDir string) string {
	return filepath.Join(realmDir, "hedge_group.ref")
}

func EnsureRealmDirs(realmDir string) error {
	for _, d := range []string{realmDir, RealmWALDir(realmDir)} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
		if err := os.Chmod(d, 0o700); err != nil {
			return err
		}
	}
	return nil
}

func CheckHedgeGroupRefAbsent(realmDir string) error {
	refPath := filepath.Join(realmDir, "hedge_group.ref")
	if _, err := os.Lstat(refPath); err == nil {
		return UsageError(fmt.Sprintf("realm %s is bound to a hedge group (%s)", realmDir, refPath))
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func AcquireRealmLock(realmDir string) (*forward.FileLock, error) {
	if err := EnsureRealmDirs(realmDir); err != nil {
		return nil, err
	}
	return forward.AcquireFileLock(RealmLockPath(realmDir), 0o700)
}

func CheckDiskFree(dir string, minFree uint64) error {
	if minFree == 0 {
		minFree = defaultMinFreeBytes
	}
	free, err := diskFreeBytes(dir)
	if err != nil {
		return err
	}
	if free < minFree {
		return fmt.Errorf("%w: %d < %d bytes", ErrDiskFull, free, minFree)
	}
	return nil
}

type RealmIPCServer struct {
	sockPath string
	ln       *net.UnixListener
	handler  func(IPCFlattenRequest) IPCFlattenResponse
	wg       sync.WaitGroup
	closed   chan struct{}
}

func StartRealmIPC(sockPath string, handler func(IPCFlattenRequest) IPCFlattenResponse) (*RealmIPCServer, error) {
	_ = forward.RemoveFile(sockPath)
	addr, err := net.ResolveUnixAddr("unix", sockPath)
	if err != nil {
		return nil, err
	}
	ln, err := net.ListenUnix("unix", addr)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(sockPath, 0o600); err != nil {
		_ = ln.Close()
		return nil, err
	}
	srv := &RealmIPCServer{sockPath: sockPath, ln: ln, handler: handler, closed: make(chan struct{})}
	srv.wg.Add(1)
	go srv.acceptLoop()
	return srv, nil
}

func (s *RealmIPCServer) acceptLoop() {
	defer s.wg.Done()
	for {
		conn, err := s.ln.AcceptUnix()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			select {
			case <-s.closed:
				return
			default:
				continue
			}
		}
		s.wg.Add(1)
		go func(c *net.UnixConn) {
			defer s.wg.Done()
			s.handleConn(c)
		}(conn)
	}
}

func (s *RealmIPCServer) handleConn(conn *net.UnixConn) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(35 * time.Second))
	if err := verifyUnixPeerUID(conn); err != nil {
		writeIPCResponse(conn, IPCFlattenResponse{Error: err.Error()})
		return
	}
	r := bufio.NewReader(conn)
	line, err := r.ReadBytes('\n')
	if err != nil && len(line) == 0 {
		writeIPCResponse(conn, IPCFlattenResponse{Error: "empty request"})
		return
	}
	var req IPCFlattenRequest
	if err := json.Unmarshal(line, &req); err != nil {
		writeIPCResponse(conn, IPCFlattenResponse{Error: err.Error()})
		return
	}
	if req.Cmd != "EMERGENCY_FLATTEN" || !req.ReduceOnly {
		writeIPCResponse(conn, IPCFlattenResponse{Error: "unsupported or non-reduce-only command"})
		return
	}
	if req.ForceVenueState {
		writeIPCResponse(conn, IPCFlattenResponse{Error: "--force-venue-state refused while live daemon owns realm.sock"})
		return
	}
	resp := s.handler(req)
	writeIPCResponse(conn, resp)
}

func writeIPCResponse(conn *net.UnixConn, resp IPCFlattenResponse) {
	if resp.RemainingPositions == nil {
		resp.RemainingPositions = map[string]int{}
	}
	b, err := json.Marshal(resp)
	if err != nil {
		return
	}
	b = append(b, '\n')
	_, _ = conn.Write(b)
}

func (s *RealmIPCServer) Close() error {
	if s == nil {
		return nil
	}
	close(s.closed)
	err := s.ln.Close()
	s.wg.Wait()
	_ = forward.RemoveFile(s.sockPath)
	return err
}

func CallRealmIPC(ctx context.Context, sockPath string, req IPCFlattenRequest) (IPCFlattenResponse, error) {
	addr, err := net.ResolveUnixAddr("unix", sockPath)
	if err != nil {
		return IPCFlattenResponse{}, err
	}
	conn, err := net.DialUnix("unix", nil, addr)
	if err != nil {
		return IPCFlattenResponse{}, err
	}
	defer func() { _ = conn.Close() }()
	deadline := time.Now().Add(30 * time.Second)
	if d, ok := ctx.Deadline(); ok {
		deadline = d
	}
	_ = conn.SetDeadline(deadline)
	b, err := json.Marshal(req)
	if err != nil {
		return IPCFlattenResponse{}, err
	}
	b = append(b, '\n')
	if _, err := conn.Write(b); err != nil {
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return IPCFlattenResponse{}, context.DeadlineExceeded
		}
		return IPCFlattenResponse{}, err
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return IPCFlattenResponse{}, context.DeadlineExceeded
		}
		return IPCFlattenResponse{}, err
	}
	var resp IPCFlattenResponse
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &resp); err != nil {
		return IPCFlattenResponse{}, err
	}
	return resp, nil
}
