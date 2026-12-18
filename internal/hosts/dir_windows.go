package hosts

import "io/fs"

// Hosts don't run on Windows, so a directory there has no identity.
func fileID(fs.FileInfo) string { return "" }
