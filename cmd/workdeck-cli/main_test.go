package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestConfigPinsNodeAndScopesClient(t *testing.T) {
	dir := t.TempDir()
	if runtime.GOOS == "windows" {
		t.Setenv("AppData", dir)
	} else if runtime.GOOS == "darwin" {
		t.Setenv("HOME", dir)
	} else {
		t.Setenv("XDG_CONFIG_HOME", dir)
	}
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id := "0123456789abcdef0123456789abcdef0123456789abcdef"
	token := "abcdef0123456789abcdef0123456789abcdef0123456789"
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ssh/nodes" || r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "invalid request", 401)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"nodes": []node{{ID: id, Name: "node-a", User: "tester", PublicKey: base64.StdEncoding.EncodeToString(pub), Online: true, Enabled: true}}})
	}))
	defer s.Close()
	c := credentials{Hub: s.URL, Token: token, ID: id}
	if err = save(c); err != nil {
		t.Fatal(err)
	}
	loaded, err := load()
	if err != nil || loaded != c {
		t.Fatal("credential round trip failed", err)
	}
	configDir, err := dirPathForTest()
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		raw, e := os.ReadFile(filepath.Join(configDir, "credentials"))
		if e != nil || bytes.Contains(raw, []byte(token)) {
			t.Fatal("Windows credential is not protected", e)
		}
	}
	if err = config(c); err != nil {
		t.Fatal(err)
	}
	configData, err := os.ReadFile(filepath.Join(configDir, "ssh_config"))
	if err != nil {
		t.Fatal(err)
	}
	known, err := os.ReadFile(filepath.Join(configDir, "known_hosts"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(configData), "Host wd-"+id+" wd-node-a") || !strings.Contains(string(configData), "StrictHostKeyChecking yes") || !strings.Contains(string(configData), "User tester") || !strings.Contains(string(known), "workdeck-"+id+" ssh-ed25519 ") {
		t.Fatal("incorrect SSH configuration")
	}
}

func dirPathForTest() (string, error) { return dir() }

func TestRejectRemoteHTTPHub(t *testing.T) {
	if _, e := validHub("http://example.com"); e == nil {
		t.Fatal("insecure remote Hub accepted")
	}
	if _, e := validHub("https://example.com/extra"); e == nil {
		t.Fatal("Hub path accepted")
	}
}
