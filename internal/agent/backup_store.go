package agent

import (
	"github.com/davasorus/computah/internal/backup"
)

type backupEntry = backup.StoreEntry
type backupIndex = backup.Store

func newBackupSessionID() string { return backup.NewSessionID() }

func backupStoreFor(root, session string) (*backupIndex, error) {
	return backup.For(root, session)
}
