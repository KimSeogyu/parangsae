package parquet

import (
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"

	"github.com/KimSeogyu/parangsae/internal/forward"
)

var errFactoryClosed = errors.New("parquet: fact iterator factory closed")

type fileStatKey struct {
	dev     uint64
	ino     uint64
	size    int64
	mtimeNs int64
}

type fdCacheEntry struct {
	path     string
	file     *os.File
	size     int64
	statKey  fileStatKey
	refCount int
	closing  bool
	elem     *list.Element
}

type fdLease struct {
	fac   *parquetFactory
	entry *fdCacheEntry
	file  *os.File
	size  int64
}

func (l *fdLease) release() error {
	if l == nil || l.file == nil {
		return nil
	}
	file, entry, fac := l.file, l.entry, l.fac
	l.file, l.entry, l.fac = nil, nil, nil
	if entry == nil || fac == nil {
		return file.Close()
	}
	fac.mu.Lock()
	entry.refCount--
	shouldClose := entry.closing && entry.refCount <= 0
	fac.mu.Unlock()
	if shouldClose {
		return file.Close()
	}
	return nil
}

type parquetFactory struct {
	mu       sync.Mutex
	closed   bool
	fdCap    int
	shaCache map[fileStatKey]string
	fdMap    map[string]*fdCacheEntry
	lru      *list.List
}

func NewFactIteratorFactory() forward.FactIteratorFactory {
	var rl syscall.Rlimit
	nofile := 256
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &rl); err == nil && rl.Cur > 0 {
		nofile = int(min(rl.Cur, 4096))
	}
	return &parquetFactory{
		fdCap:    min(256, max(64, nofile/4)),
		shaCache: make(map[fileStatKey]string),
		fdMap:    make(map[string]*fdCacheEntry),
		lru:      list.New(),
	}
}

func statKeyFromInfo(info os.FileInfo) (fileStatKey, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fileStatKey{}, false
	}
	return fileStatKey{uint64(st.Dev), uint64(st.Ino), info.Size(), info.ModTime().UnixNano()}, true
}

func (f *parquetFactory) InspectManifest(manifestPath string) (forward.ManifestMeta, error) {
	if f == nil {
		return forward.ManifestMeta{}, errFactoryClosed
	}
	_, meta, err := readAndValidateManifest(manifestPath)
	return meta, err
}

func (f *parquetFactory) Open(manifestPath string, filter forward.RangeFilter) (forward.FactIterator, forward.ManifestMeta, error) {
	if f == nil {
		return nil, forward.ManifestMeta{}, errFactoryClosed
	}
	doc, meta, err := readAndValidateManifest(manifestPath)
	if err != nil {
		return nil, forward.ManifestMeta{}, err
	}
	if meta.Split != "dev" {
		return nil, forward.ManifestMeta{}, fmt.Errorf("%w: split %q requires OpenHoldout", forward.ErrInvalidEntry, meta.Split)
	}
	return f.openPlanned(manifestPath, meta, doc, filter)
}

func (f *parquetFactory) OpenHoldout(token *forward.HoldoutUnlockToken, manifestPath string, filter forward.RangeFilter) (forward.FactIterator, forward.ManifestMeta, error) {
	if f == nil {
		return nil, forward.ManifestMeta{}, errFactoryClosed
	}
	doc, meta, err := readAndValidateManifest(manifestPath)
	if err != nil {
		return nil, forward.ManifestMeta{}, err
	}
	if meta.Split != "holdout" {
		return nil, forward.ManifestMeta{}, fmt.Errorf("%w: split %q is not holdout", forward.ErrInvalidEntry, meta.Split)
	}
	if err := token.Consume(meta.ManifestSHA256); err != nil {
		return nil, forward.ManifestMeta{}, err
	}
	return f.openPlanned(manifestPath, meta, doc, filter)
}

func (f *parquetFactory) Close() error {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return nil
	}
	f.closed = true
	var toClose []*os.File
	for _, entry := range f.fdMap {
		if entry.refCount <= 0 {
			toClose = append(toClose, entry.file)
		} else {
			entry.closing = true
		}
	}
	f.fdMap, f.shaCache = nil, nil
	f.lru.Init()
	f.mu.Unlock()
	var firstErr error
	for _, file := range toClose {
		if err := file.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (f *parquetFactory) verifyPartitionSHA(baseDir string, p partitionEntry) error {
	if err := checkNoSymlinkSubdirs(baseDir, p.Path); err != nil {
		return err
	}
	file, info, err := openRegularNoFollow(filepath.Join(baseDir, filepath.FromSlash(p.Path)))
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	return f.verifyFileSHA(file, info, p.SHA256)
}

func (f *parquetFactory) verifyFileSHA(file *os.File, info os.FileInfo, wantSHA string) error {
	sk, hasSK := statKeyFromInfo(info)
	if hasSK {
		f.mu.Lock()
		if f.closed {
			f.mu.Unlock()
			return errFactoryClosed
		}
		cached, hit := f.shaCache[sk]
		f.mu.Unlock()
		if hit {
			if cached != wantSHA {
				return fmt.Errorf("%w: cached sha mismatch", forward.ErrHashMismatch)
			}
			return nil
		}
	}
	h := sha256.New()
	if _, err := io.Copy(h, io.NewSectionReader(file, 0, info.Size())); err != nil {
		return err
	}
	gotSHA := hex.EncodeToString(h.Sum(nil))
	if hasSK {
		f.mu.Lock()
		if !f.closed && f.shaCache != nil {
			f.shaCache[sk] = gotSHA
		}
		f.mu.Unlock()
	}
	if gotSHA != wantSHA {
		return fmt.Errorf("%w: got %s want %s", forward.ErrHashMismatch, gotSHA, wantSHA)
	}
	return nil
}

func (f *parquetFactory) acquireLease(baseDir string, p partitionEntry) (*fdLease, error) {
	if err := checkNoSymlinkSubdirs(baseDir, p.Path); err != nil {
		return nil, err
	}
	absPath := filepath.Join(baseDir, filepath.FromSlash(p.Path))
	info, err := os.Lstat(absPath)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not regular", errInvalidManifest, absPath)
	}
	if lease, ok := f.tryReuseLease(absPath, info, p.SHA256); ok {
		return lease, nil
	}
	file, fInfo, err := openRegularNoFollow(absPath)
	if err != nil {
		return nil, err
	}
	if err := f.verifyFileSHA(file, fInfo, p.SHA256); err != nil {
		_ = file.Close()
		return nil, err
	}
	sk, hasSK := statKeyFromInfo(fInfo)
	if !hasSK {
		return &fdLease{file: file, size: fInfo.Size()}, nil
	}
	return f.insertLease(absPath, file, fInfo.Size(), sk)
}

func (f *parquetFactory) tryReuseLease(absPath string, info os.FileInfo, wantSHA string) (*fdLease, bool) {
	sk, hasSK := statKeyFromInfo(info)
	if !hasSK {
		return nil, false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return nil, false
	}
	entry, ok := f.fdMap[absPath]
	if !ok || f.shaCache[sk] != wantSHA {
		return nil, false
	}
	if entry.statKey != sk {
		f.dropEntryLocked(entry)
		return nil, false
	}
	entry.refCount++
	f.lru.MoveToFront(entry.elem)
	return &fdLease{fac: f, entry: entry, file: entry.file, size: entry.size}, true
}

func (f *parquetFactory) insertLease(absPath string, file *os.File, size int64, sk fileStatKey) (*fdLease, error) {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		_ = file.Close()
		return nil, errFactoryClosed
	}
	if existing, ok := f.fdMap[absPath]; ok && existing.statKey == sk {
		existing.refCount++
		f.lru.MoveToFront(existing.elem)
		f.mu.Unlock()
		_ = file.Close()
		return &fdLease{fac: f, entry: existing, file: existing.file, size: existing.size}, nil
	}
	var evicted *os.File
	if len(f.fdMap) >= f.fdCap {
		evicted = f.evictOneLRULocked()
		if len(f.fdMap) >= f.fdCap {
			f.mu.Unlock()
			return &fdLease{file: file, size: size}, nil
		}
	}
	entry := &fdCacheEntry{path: absPath, file: file, size: size, statKey: sk, refCount: 1}
	entry.elem = f.lru.PushFront(entry)
	f.fdMap[absPath] = entry
	f.mu.Unlock()
	if evicted != nil {
		_ = evicted.Close()
	}
	return &fdLease{fac: f, entry: entry, file: file, size: size}, nil
}

func (f *parquetFactory) dropEntryLocked(entry *fdCacheEntry) {
	delete(f.fdMap, entry.path)
	if entry.elem != nil {
		f.lru.Remove(entry.elem)
		entry.elem = nil
	}
	if entry.refCount <= 0 {
		_ = entry.file.Close()
	} else {
		entry.closing = true
	}
}

func (f *parquetFactory) evictOneLRULocked() *os.File {
	for el := f.lru.Back(); el != nil; el = el.Prev() {
		entry := el.Value.(*fdCacheEntry)
		if entry.refCount <= 0 {
			delete(f.fdMap, entry.path)
			f.lru.Remove(el)
			entry.elem = nil
			return entry.file
		}
	}
	return nil
}
