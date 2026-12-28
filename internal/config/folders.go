package config

import (
	"path/filepath"
	"runtime"
)

// defaultFolders returns the cache folder and the folder of the build slots. The slots are not in a
// cache folder: when somebody empties that, running builds would not count anymore.
func defaultFolders(goos string, getenv func(string) string) (cache, slots string) {
	home := getenv("HOME")
	if goos == "darwin" {
		return filepath.Join(home, "Library", "Caches", "super-build"),
			filepath.Join(home, "Library", "Application Support", "super-build", "slots")
	}
	xdg := func(name string, fallback ...string) string {
		if dir := getenv(name); filepath.IsAbs(dir) { // the XDG rules ignore a relative path
			return dir
		}
		return filepath.Join(append([]string{home}, fallback...)...)
	}
	return filepath.Join(xdg("XDG_CACHE_HOME", ".cache"), "super-build"),
		filepath.Join(xdg("XDG_STATE_HOME", ".local", "state"), "super-build", "slots")
}

// HasXcode reports whether this system can have a real Xcode.
func HasXcode() bool { return runtime.GOOS == "darwin" }
