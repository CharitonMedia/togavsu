package trust

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"errors"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// A statement file that waits on the Import page's CSV mapping or statement pick stays
// on the server in bank_import_uploads, and the page's form carries only the row's id
// (B3-ALL-04: no page holds a bank account number). The bytes are sealed with a key
// this process makes at start and never writes anywhere, so the table holds nothing
// readable and a restart makes every waiting file unreadable; the person picks the file
// again. A row belongs to the person who uploaded it and one trust account, and lasts
// no longer than the firm's idle sign-out time (security.idle_timeout).

// errUploadGone is the plain error when a waiting file can't be read back.
var errUploadGone = domain.Invalid("file", "The file you picked isn't on the server any more. Pick it again and import.")

func newUploadKey() ([]byte, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	return key, nil
}

func (s *Service) uploadAEAD() (cipher.AEAD, error) {
	block, err := aes.NewCipher(s.uploadKey)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// uploadBinding ties sealed bytes to their row, person and account.
func uploadBinding(id, user, account domain.ID) []byte {
	return []byte("togavsu/bank-import-upload/v1|" + string(id) + "|" + string(user) + "|" + string(account))
}

// uploadLife is how long a waiting file is kept: the firm's idle sign-out time.
func (s *Service) uploadLife(ctx context.Context) (time.Duration, error) {
	raw, err := s.settings.Get(ctx, "security.idle_timeout")
	if err != nil {
		return 0, err
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, err
	}
	if d <= 0 {
		return 0, errors.New("trust: security.idle_timeout is not a positive duration")
	}
	return d, nil
}

// stageUpload keeps a statement file for the person's next Import form and returns the
// id the form carries. The person's earlier waiting file for the account and every
// expired row are deleted first.
func (s *Service) stageUpload(ctx context.Context, who domain.Principal, account domain.ID, name string, data []byte) (domain.ID, error) {
	if err := s.allowReconWrite(ctx, who); err != nil {
		return "", err
	}
	if _, err := s.reconAccount(ctx, who, account); err != nil {
		return "", err
	}
	life, err := s.uploadLife(ctx)
	if err != nil {
		return "", err
	}
	now := s.now()
	user := actorID(who)
	if _, err := s.db.ExecContext(ctx, `DELETE FROM bank_import_uploads WHERE created_at < $1 OR (created_by = $2 AND trust_account_id = $3)`,
		now.Add(-life), string(user), string(account)); err != nil {
		return "", err
	}
	id, err := s.newID()
	if err != nil {
		return "", err
	}
	aead, err := s.uploadAEAD()
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := aead.Seal(nonce, nonce, data, uploadBinding(id, user, account))
	if _, err := s.db.ExecContext(ctx, `INSERT INTO bank_import_uploads (id, created_at, created_by, trust_account_id, file_name, content) VALUES ($1,$2,$3,$4,$5,$6)`,
		string(id), now, string(user), string(account), maskNumbers(name), sealed); err != nil {
		return "", err
	}
	return id, nil
}

// stagedUpload reads back the person's waiting file for the account.
func (s *Service) stagedUpload(ctx context.Context, who domain.Principal, account, id domain.ID) (string, []byte, error) {
	if err := s.allowReconWrite(ctx, who); err != nil {
		return "", nil, err
	}
	if _, err := s.reconAccount(ctx, who, account); err != nil {
		return "", nil, err
	}
	life, err := s.uploadLife(ctx)
	if err != nil {
		return "", nil, err
	}
	user := actorID(who)
	var name string
	var sealed []byte
	err = s.db.QueryRowContext(ctx, `SELECT file_name, content FROM bank_import_uploads WHERE id = $1 AND created_by = $2 AND trust_account_id = $3 AND created_at >= $4`,
		string(id), string(user), string(account), s.now().Add(-life)).Scan(&name, &sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, errUploadGone
	}
	if err != nil {
		return "", nil, err
	}
	aead, err := s.uploadAEAD()
	if err != nil {
		return "", nil, err
	}
	if len(sealed) < aead.NonceSize() {
		return "", nil, errUploadGone
	}
	data, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], uploadBinding(id, user, account))
	if err != nil {
		return "", nil, errUploadGone
	}
	return name, data, nil
}

// dropUpload deletes the person's waiting file once its import is done.
func (s *Service) dropUpload(ctx context.Context, who domain.Principal, id domain.ID) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM bank_import_uploads WHERE id = $1 AND created_by = $2`, string(id), string(actorID(who)))
	return err
}
