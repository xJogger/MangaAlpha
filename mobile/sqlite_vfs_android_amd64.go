package mobile

import (
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/unix"
	"modernc.org/libc"
	sqlite "modernc.org/sqlite/lib"
)

// Whitelisted init() hook + unsafe.Pointer SQLite Unix VFS FxSetSystemCall override:
// Android's x86_64 seccomp sandbox rejects legacy path syscalls with SIGSYS, so we
// redirect them to *at variants before any SQLite DB opens. INVARIANT(§5.8, §6.12)
func init() {
	configureSQLiteVFS = configureAndroidAMD64SQLiteVFS
}

// Android's x86_64 app sandbox allows the *at syscalls in place of the
// legacy path syscalls used by modernc's Linux x86_64 SQLite VFS.
func configureAndroidAMD64SQLiteVFS() error {
	tls := libc.NewTLS()
	defer tls.Close()
	addr := sqlite.Xsqlite3_vfs_find(tls, 0)
	if addr == 0 {
		return errors.New("find SQLite Unix VFS")
	}
	// The translated SQLite C API represents pointers as uintptr. Its VFS
	// and the callbacks below live for the process lifetime.
	vfs := *(**sqlite.Tsqlite3_vfs)(unsafe.Pointer(&addr))
	if vfs.FiVersion < 3 || vfs.FxSetSystemCall == 0 {
		return errors.New("SQLite Unix VFS does not support system call overrides")
	}
	setSystemCall := *(*func(*libc.TLS, uintptr, uintptr, uintptr) int32)(unsafe.Pointer(&vfs.FxSetSystemCall))
	for _, call := range []struct {
		name string
		fn   any
	}{
		{"access", sqliteAccessAt},
		{"open", sqliteOpenAt},
		{"stat", sqliteStatAt},
		{"lstat", sqliteLstatAt},
		{"unlink", sqliteUnlinkAt},
		{"readlink", sqliteReadlinkAt},
		{"mkdir", sqliteMkdirAt},
		{"rmdir", sqliteRmdirAt},
	} {
		name, err := libc.CString(call.name)
		if err != nil {
			return err
		}
		// ccgo stores the data word of the function interface as the callback.
		callback := (*[2]uintptr)(unsafe.Pointer(&call.fn))[1]
		result := setSystemCall(tls, addr, name, callback)
		libc.Xfree(tls, name)
		if result != sqlite.SQLITE_OK {
			return fmt.Errorf("configure SQLite Unix VFS %s: %d", call.name, result)
		}
	}
	return nil
}

func sqliteAccessAt(tls *libc.TLS, path uintptr, mode int32) int32 {
	return libc.Xfaccessat(tls, unix.AT_FDCWD, path, mode, 0)
}

func sqliteOpenAt(tls *libc.TLS, path uintptr, flags, mode int32) int32 {
	args := tls.Alloc(16)
	defer tls.Free(16)
	return libc.Xopenat(tls, unix.AT_FDCWD, path, flags, libc.VaList(args+8, mode))
}

func sqliteStatAt(tls *libc.TLS, path, stat uintptr) int32 {
	return sqliteFstatat(tls, path, stat, 0)
}

func sqliteLstatAt(tls *libc.TLS, path, stat uintptr) int32 {
	return sqliteFstatat(tls, path, stat, unix.AT_SYMLINK_NOFOLLOW)
}

func sqliteFstatat(tls *libc.TLS, path, stat uintptr, flags int64) int32 {
	// The x86_64 Linux stat layout matches the buffer expected by the VFS.
	// libc.Xfstatat can turn these requests back into legacy stat/lstat.
	result := libc.X__syscall4(tls, unix.SYS_NEWFSTATAT, unix.AT_FDCWD, int64(path), int64(stat), flags)
	return int32(libc.X__syscall_ret(tls, uint64(result)))
}

func sqliteUnlinkAt(tls *libc.TLS, path uintptr) int32 {
	return libc.Xunlinkat(tls, unix.AT_FDCWD, path, 0)
}

func sqliteReadlinkAt(tls *libc.TLS, path, buffer uintptr, size uint64) int64 {
	return libc.Xreadlinkat(tls, unix.AT_FDCWD, path, buffer, size)
}

func sqliteMkdirAt(tls *libc.TLS, path uintptr, mode uint32) int32 {
	return libc.Xmkdirat(tls, unix.AT_FDCWD, path, mode)
}

func sqliteRmdirAt(tls *libc.TLS, path uintptr) int32 {
	return libc.Xunlinkat(tls, unix.AT_FDCWD, path, unix.AT_REMOVEDIR)
}
