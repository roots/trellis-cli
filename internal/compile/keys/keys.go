// Package keys embeds offline-verified APT repository signing keyrings
// delivered as core/v1 file resources in phase repos.
package keys

import _ "embed"

//go:embed nginx.asc
var Nginx []byte

//go:embed mariadb.asc
var MariaDB []byte

//go:embed sury-php.gpg
var SuryPHP []byte
