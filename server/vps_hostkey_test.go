package server

import (
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestVPSHostKeyCallbackAcceptsBareHostname(t *testing.T) {
	dir := t.TempDir()
	s := &Server{m: &Manager{dir: dir}}
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	// 先记录指纹，再分别用「带端口」和「不带端口」的 hostname 校验。
	if err := appendKnownHost(filepath.Join(dir, "vps_known_hosts"), "192.0.2.10:22", sshPub); err != nil {
		t.Fatal(err)
	}
	cb := s.vpsHostKeyCallback()
	remote := &net.TCPAddr{IP: net.IPv4(192, 0, 2, 10), Port: 22}
	for _, host := range []string{"192.0.2.10:22", "192.0.2.10"} {
		if err := cb(host, remote, sshPub); err != nil {
			t.Fatalf("host %q 应该匹配已记录指纹，却失败: %v", host, err)
		}
	}
	// 未知主机：首次连接应放行并落盘。
	if err := cb("192.0.2.11", remote, sshPub); err != nil {
		t.Fatalf("未知主机应首次信任: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "vps_known_hosts"))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) == "" {
		t.Fatal("known_hosts 应包含新主机")
	}
}
