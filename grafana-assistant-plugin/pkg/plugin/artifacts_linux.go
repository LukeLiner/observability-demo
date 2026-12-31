package plugin

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// Pin each directory while opening the next one. Never follow a symlink
// created by an agent, even if it replaces an entry after enumeration.
func (d outputDir) open(create bool) (*os.File, error) {
	dir, err := os.Open(d.workspace)
	if err != nil {
		return nil, err
	}
	for _, name := range []string{"output", d.owner, d.turn} {
		parent := int(dir.Fd())
		if create {
			err := unix.Mkdirat(parent, name, 0700)
			if err != nil && (err != unix.EEXIST || name == d.turn) {
				dir.Close()
				return nil, err
			}
		}
		fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		dir.Close()
		if err != nil {
			return nil, err
		}
		dir = os.NewFile(uintptr(fd), name)
	}
	return dir, nil
}

func openArtifact(dir *os.File, name string) (*os.File, int64, error) {
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, 0, err
	}
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil || stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Nlink != 1 {
		unix.Close(fd)
		return nil, 0, os.ErrPermission
	}
	return os.NewFile(uintptr(fd), name), stat.Size, nil
}

func saveMarkdown(dir *os.File, text string) error {
	for i := 0; i < 100; i++ {
		name := "answer.md"
		if i > 0 {
			name = fmt.Sprintf("answer-%d.md", i)
		}
		fd, err := unix.Openat(int(dir.Fd()), name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC, 0600)
		if err == unix.EEXIST {
			continue
		}
		if err != nil {
			return err
		}
		f := os.NewFile(uintptr(fd), name)
		_, err = f.WriteString(text)
		closeErr := f.Close()
		if err != nil {
			return err
		}
		return closeErr
	}
	return os.ErrExist
}
