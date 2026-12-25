package forward

import (
	"os"
)

func RemoveFile(path string) error {
	if err := requireFileName(path); err != nil {
		return err
	}
	return os.Remove(path)
}

func SyncDir(dir string) error {
	df, err := os.Open(dir)
	if err != nil {
		return err
	}
	syncErr := df.Sync()
	closeErr := df.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}
