// Package databases creates and removes MySQL/MariaDB and PostgreSQL
// databases for site owners: one database plus one login of the same name,
// scoped to that database only, always prefixed with the owner's system user.
package databases

import (
	"crypto/rand"
	"math/big"
	"regexp"
	"strings"

	"github.com/sadorect/mycpanel/agent/internal/domains"
)

var (
	// <owner>_<suffix>; 32 characters is MySQL's login-name limit.
	nameRe     = regexp.MustCompile(`^[a-z][a-z0-9]{2,15}_[a-z0-9]+(_[a-z0-9]+)*$`)
	passwordRe = regexp.MustCompile(`^[A-Za-z0-9!#$%&()*+,\-./:;<=>?@\[\]^_{|}~]{12,128}$`)
)

const maxName = 32

// ValidateName checks a full database name such as "shop_wp" for owner "shop".
func ValidateName(owner, name string) error {
	if err := domains.ValidateUser(owner); err != nil {
		return err
	}
	if len(name) > maxName || !nameRe.MatchString(name) {
		return domains.Invalid("database name must be <owner>_<name>: lowercase letters, digits and single underscores, at most 32 characters")
	}
	if !strings.HasPrefix(name, owner+"_") {
		return domains.Invalid("database name must start with the owner's system user followed by _ (\"" + owner + "_\")")
	}
	return nil
}

// ValidatePassword accepts 12-128 printable ASCII characters without quotes,
// backslashes or spaces, so a password can never break out of an SQL literal.
func ValidatePassword(p string) error {
	if !passwordRe.MatchString(p) {
		return domains.Invalid("password must be 12-128 characters: letters, digits and punctuation except quotes, backslash, backtick and space")
	}
	return nil
}

const pwAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"

// GeneratePassword returns 24 characters from an unambiguous alphabet (~140 bits).
func GeneratePassword() (string, error) {
	b := make([]byte, 24)
	max := big.NewInt(int64(len(pwAlphabet)))
	for i := range b {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", err
		}
		b[i] = pwAlphabet[n.Int64()]
	}
	return string(b), nil
}
