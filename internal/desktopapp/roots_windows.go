package desktopapp

import "golang.org/x/sys/windows"

func roots() []entry {
	dirs := []entry{}
	mask, _ := windows.GetLogicalDrives()
	for i := 0; i < 26; i++ {
		if mask&(1<<i) != 0 {
			path := string(rune('A'+i)) + ":\\"
			dirs = append(dirs, entry{Name: path, Path: path, IsDir: true})
		}
	}
	return dirs
}
