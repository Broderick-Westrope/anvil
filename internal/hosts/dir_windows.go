package hosts

import "io/fs"

func fileID(fs.FileInfo) string { return "" }
