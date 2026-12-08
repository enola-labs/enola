package cppextractor

import (
	"path"
	"strings"
)

// systemHeaders are the C library, POSIX and common platform headers: an include
// of one that names no file in the tree is the toolchain's, not a header the
// build generates (unplacedInclude).
var systemHeaders = func() map[string]bool {
	m := map[string]bool{}
	for _, h := range strings.Fields(`
		assert.h complex.h ctype.h errno.h fenv.h float.h inttypes.h iso646.h limits.h
		locale.h math.h setjmp.h signal.h stdalign.h stdarg.h stdatomic.h stdbool.h
		stddef.h stdint.h stdio.h stdlib.h stdnoreturn.h string.h tgmath.h threads.h
		time.h uchar.h wchar.h wctype.h
		aio.h arpa/inet.h cpio.h dirent.h dlfcn.h fcntl.h fmtmsg.h fnmatch.h ftw.h
		glob.h grp.h iconv.h langinfo.h libgen.h monetary.h mqueue.h ndbm.h net/if.h
		netdb.h netinet/in.h netinet/tcp.h nl_types.h poll.h pthread.h pwd.h regex.h
		sched.h search.h semaphore.h spawn.h strings.h stropts.h syslog.h tar.h
		termios.h trace.h ulimit.h unistd.h utime.h utmpx.h wordexp.h
		alloca.h malloc.h memory.h endian.h byteswap.h err.h error.h execinfo.h
		features.h getopt.h ifaddrs.h link.h mntent.h paths.h pty.h shadow.h
		sysexits.h ucontext.h values.h elf.h libintl.h argp.h
		windows.h winsock2.h ws2tcpip.h io.h process.h direct.h conio.h tchar.h
		intrin.h immintrin.h emmintrin.h xmmintrin.h arm_neon.h cpuid.h x86intrin.h
		omp.h
	`) {
		m[h] = true
	}
	return m
}()

// systemHeaderDirs are directories only the toolchain or the platform provides.
var systemHeaderDirs = []string{"sys/", "bits/", "gnu/", "mach/", "mach-o/", "libkern/", "os/",
	"CoreFoundation/", "Foundation/", "TargetConditionals.h"}

// isSystemHeader reports whether include names a header the toolchain or the
// platform provides: a C or POSIX header, one under a system directory, or a C++
// standard header (which has no extension).
func isSystemHeader(include string) bool {
	include = path.Clean(include)
	if systemHeaders[include] || path.Ext(include) == "" {
		return true
	}
	for _, dir := range systemHeaderDirs {
		if strings.HasPrefix(include, dir) {
			return true
		}
	}
	return false
}

// freestandingHeaders are the C headers a freestanding or BPF build uses for
// types and constants alone (stdint.h, errno.h's codes): they say nothing of
// whether the program links the C library.
var freestandingHeaders = map[string]bool{
	"errno.h": true, "float.h": true, "inttypes.h": true, "iso646.h": true, "limits.h": true,
	"stdalign.h": true, "stdarg.h": true, "stdatomic.h": true, "stdbool.h": true,
	"stddef.h": true, "stdint.h": true, "stdnoreturn.h": true, "string.h": true,
}

// isHostedHeader reports whether include names the C library's, the platform's
// or the C++ standard library's header, short of a freestanding one: a file
// including it is a program built against them.
func isHostedHeader(include string) bool {
	return isSystemHeader(include) && !freestandingHeaders[path.Clean(include)]
}
