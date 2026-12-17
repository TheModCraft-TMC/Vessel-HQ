package portainer

import (
	"io"
)

type ReadTransaction interface {
	GetObject(bucketName string, key []byte, object any) error
	GetRawBytes(bucketName string, key []byte) ([]byte, error)
	GetAll(bucketName string, obj any, append func(o any) (any, error)) error
	GetAllWithKeyPrefix(bucketName string, keyPrefix []byte, obj any, append func(o any) (any, error)) error
	KeyExists(bucketName string, key []byte) (bool, error)
}

type Transaction interface {
	ReadTransaction

	SetServiceName(bucketName string) error
	UpdateObject(bucketName string, key []byte, object any) error
	DeleteObject(bucketName string, key []byte) error
	CreateObject(bucketName string, fn func(uint64) (int, any)) error
	CreateObjectWithId(bucketName string, id int, obj any) error
	CreateObjectWithStringId(bucketName string, id []byte, obj any) error
	DeleteAllObjects(bucketName string, obj any, matching func(o any) (id int, ok bool)) error
	GetNextIdentifier(bucketName string) int
}

// BackupRewrite returns the changed plaintext value of one record and whether
// it changed anything.
type BackupRewrite func(value []byte) ([]byte, bool, error)

// BackupRewrites maps a bucket name to the rewrite applied to each of its
// records before a copy of the database leaves this host.
type BackupRewrites map[string]BackupRewrite

type Connection interface {
	Transaction

	Open() error
	Close() error

	UpdateTx(fn func(Transaction) error) error
	UpdateTxBatch(fn func(Transaction) error) error
	BatchingEnabled() bool
	ViewTx(fn func(Transaction) error) error

	// write the db contents to filename as json (the schema needs defining)
	ExportRaw(filename string) error

	// BackupTo writes a compacted copy of the database to w with rewrites
	// applied. Pages the live file no longer uses are not copied.
	// TODO: this one is very database specific atm
	BackupTo(w io.Writer, rewrites BackupRewrites) error
	// RewriteDatabaseFile applies rewrites to the database file at path, a
	// copy that is not open, and replaces it with a compacted copy.
	RewriteDatabaseFile(path string, rewrites BackupRewrites) error
	GetDatabaseFileName() string
	GetDatabaseFilePath() string
	GetStorePath() string
	GetDatabaseFileSize() (int64, error)

	IsEncryptedStore() bool
	NeedsEncryptionMigration() (bool, error)
	SetEncrypted(encrypted bool) error

	BackupMetadata() (map[string]any, error)
	RestoreMetadata(s map[string]any) error

	UpdateObjectFunc(bucketName string, key []byte, object any, updateFn func()) error
	ConvertToKey(v int) []byte
}
