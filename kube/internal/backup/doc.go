// Package backup saves the state of a node to one file and puts it back.
//
// A backup has the SQLite database, the certificates and keys, the secrets
// encryption key, and the settings. It does not have volumes, images, or an
// external database.
//
// A restore puts the new files beside the old ones first, and then renames
// them. A record of the renames lets the next start of the server finish them
// after a power cut, so a node never starts with half of a backup.
package backup
