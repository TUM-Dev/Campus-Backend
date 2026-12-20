package model

type AdminSession struct {
	TokenHash string `gorm:"column:token_hash;type:char(64);primaryKey"`
	Issuer    string `gorm:"column:issuer;type:varchar(255);not null"`
	Subject   string `gorm:"column:subject;type:varchar(255);not null"`
	CSRFToken string `gorm:"column:csrf_token;type:char(64);not null"`
	// ExpiresAt is a Unix timestamp in seconds, so it does not depend on the connection's time zone.
	ExpiresAt int64 `gorm:"column:expires_at;type:bigint;not null;index"`
	// DisplayName, IsAdmin and ClubIDs are populated in memory from the allowlists per request.
	DisplayName string   `gorm:"-"`
	IsAdmin     bool     `gorm:"-"`
	ClubIDs     []uint64 `gorm:"-"`
}
