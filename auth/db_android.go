//go:build android

package auth

import (
	"errors"

	"anthology-dav/config"
)

var (
	ErrUserNotFound      = errors.New("kullanıcı bulunamadı")
	ErrUserAlreadyExists = errors.New("bu kullanıcı adı zaten kullanılıyor")
	ErrInvalidPassword   = errors.New("şifre hatalı")
	ErrInvalidUsername   = errors.New("geçersiz kullanıcı adı")
	ErrInvalidPassLength = errors.New("geçersiz şifre uzunluğu")
	ErrSessionExpired    = errors.New("oturum süresi doldu")
	errAndroidNoSQLite   = errors.New("multi-user SQLite is disabled on Android on-device server")
)

type Database struct{}

func DB() *Database                          { return &Database{} }
func InitDB(dbPath string) (*Database, error) { return &Database{}, nil }
func (d *Database) Close() error              { return nil }
func (d *Database) Register(username, password string) (*User, error) {
	return nil, errAndroidNoSQLite
}
func (d *Database) Authenticate(username, password string) (*User, error) {
	return nil, errAndroidNoSQLite
}
func (d *Database) GetUserByUsername(username string) (*User, error) {
	return nil, errAndroidNoSQLite
}
func (d *Database) GetUserByID(id int64) (*User, error) {
	return nil, errAndroidNoSQLite
}
func (d *Database) CreateSession(userID int64) (*Session, error) {
	return nil, errAndroidNoSQLite
}
func (d *Database) ValidateSession(token string) (*User, error) {
	return nil, errAndroidNoSQLite
}
func (d *Database) DeleteSession(token string) error { return nil }
func (d *Database) AddUserLibraryItem(userID int64, item config.LibraryItem) error {
	return errAndroidNoSQLite
}
func (d *Database) RemoveUserLibraryItem(userID int64, itemID string) error {
	return errAndroidNoSQLite
}
func (d *Database) GetUserLibrary(userID int64) ([]config.LibraryItem, error) {
	return nil, nil
}
func (d *Database) GetUserLibraryByType(userID int64, mediaType string) ([]config.LibraryItem, error) {
	return nil, nil
}
func (d *Database) GetUserLibraryItemByTMDB(userID int64, mediaType string, tmdbID int) (*config.LibraryItem, bool) {
	return nil, false
}
func (d *Database) UpdateUserProvider(userID int64, itemID, provider string) error {
	return errAndroidNoSQLite
}
func (d *Database) UpdateUserItemSeasons(userID int64, itemID string, seasons []config.LibrarySeason, altTitles []string) error {
	return errAndroidNoSQLite
}
