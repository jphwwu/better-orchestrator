//go:build darwin

package sandboxtest

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// AssertResolverAccess probes the writing runtime's socket boundary without sending a DNS query.
func AssertResolverAccess(t *testing.T, profile string) {
	t.Helper()
	t.Run("profile", func(t *testing.T) {
		deny := strings.LastIndex(profile, "(deny network-outbound (remote unix-socket))")
		allow := strings.LastIndex(profile, `(allow network-outbound (literal "/private/var/run/mDNSResponder"))`)
		if deny < 0 || allow <= deny {
			t.Fatal("missing resolver exception after Unix socket denial")
		}
	})

	probe := func(t *testing.T, path string, wantDenied bool) {
		t.Helper()
		const connect = `use Socket;
use Errno qw(EPERM);
socket(my $socket, AF_UNIX, SOCK_STREAM, 0) or die "socket: $!";
my $connected = connect($socket, sockaddr_un($ARGV[0]));
if ($ARGV[1] eq "true") {
    die "expected EPERM: $!" unless !$connected && $! == EPERM;
} else {
    die "connect: $!" unless $connected;
}
`
		cmd := exec.Command("/usr/bin/sandbox-exec", "-p", profile, "/usr/bin/perl", "-e", connect, path, strconv.FormatBool(wantDenied))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("connect to %s: %v: %s", path, err, out)
		}
	}
	t.Run("resolver", func(t *testing.T) { probe(t, "/private/var/run/mDNSResponder", false) })
	t.Run("other_socket", func(t *testing.T) {
		// Use a short directory to fit the Darwin Unix socket address limit.
		dir, err := os.MkdirTemp("/private/tmp", "bo-socket-")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(dir)

		path := filepath.Join(dir, "service")
		listener, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()

		probe(t, path, true)
	})
}
