package library

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"q2-audiobookshelf/internal/q2"
)

// Credentials is the signed-in state, as JSON in .audiobookshelf/credentials: the server, the
// token the login gave, the user it belongs to, and the book library the app browses. exFAT
// cannot keep the file private (no permissions), so the app's README and its sign-out row both
// tell the user to use a dedicated non-admin Audiobookshelf user.
type Credentials struct {
	Server      string `json:"server"`
	Token       string `json:"token"`
	Username    string `json:"username"`
	UserID      string `json:"userId"`
	LibraryID   string `json:"libraryId"`
	LibraryName string `json:"libraryName"`
	NoDownload  bool   `json:"noDownload,omitempty"` // permissions.download was false at sign-in
}

// ErrNoCredentials is a start with nothing stored yet: the first run.
var ErrNoCredentials = errors.New("no credentials")

// LoadCredentials reads the file; ErrNoCredentials when there is none or it doesn't parse.
func LoadCredentials(dir string) (Credentials, error) {
	b, err := os.ReadFile(filepath.Join(dir, "credentials"))
	if err != nil {
		return Credentials{}, ErrNoCredentials
	}
	var c Credentials
	if err := json.Unmarshal(b, &c); err != nil || c.Server == "" || c.Token == "" {
		return Credentials{}, ErrNoCredentials
	}
	return c, nil
}

// SaveCredentials writes the file whole (a temp file renamed into place, as every card write).
func SaveCredentials(dir string, c Credentials) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return q2.WriteFile(filepath.Join(dir, "credentials"), b)
}

// ClearCredentials removes the file: signed out.
func ClearCredentials(dir string) error {
	err := os.Remove(filepath.Join(dir, "credentials"))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}
