package agent

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"workdeck/internal/protocol"
)

var codexVersionPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)

func inspectCodexCLI(ctx context.Context) (*protocol.CodexCLIStatus, error) {
	path, err := exec.LookPath("codex")
	if errors.Is(err, exec.ErrNotFound) {
		return &protocol.CodexCLIStatus{}, nil
	}
	if err != nil {
		return nil, errors.New("无法检查 Codex 命令")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, path, "--version").Output()
	if err != nil {
		return nil, errors.New("已找到 Codex，但无法读取版本")
	}
	version := strings.TrimSpace(string(output))
	if len(version) > 128 || !strings.HasPrefix(version, "codex-cli ") {
		return nil, errors.New("已找到 Codex，但版本输出无法识别")
	}
	return &protocol.CodexCLIStatus{Installed: true, Version: strings.TrimPrefix(version, "codex-cli ")}, nil
}

type codexPackage struct {
	Version string `json:"version"`
	Dist    struct {
		Tarball   string `json:"tarball"`
		Integrity string `json:"integrity"`
	} `json:"dist"`
}

// Workdeck keeps its managed installation in the service user's home. A node
// with an existing unrelated installation keeps using its existing binary.
func installCodexCLI(ctx context.Context) (string, error) {
	arch, triplet := "", ""
	switch runtime.GOARCH {
	case "amd64":
		arch, triplet = "x64", "x86_64-unknown-linux-musl"
	case "arm64":
		arch, triplet = "arm64", "aarch64-unknown-linux-musl"
	default:
		return "", errors.New("此节点 CPU 架构暂不支持自动安装")
	}
	if runtime.GOOS != "linux" {
		return "", errors.New("此节点系统暂不支持自动安装")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	root := filepath.Join(home, ".local", "share", "workdeck-codex")
	link := filepath.Join(home, ".local", "bin", "codex")
	if os.Geteuid() == 0 {
		root = "/usr/local/lib/workdeck-codex"
		link = "/usr/local/bin/codex"
	}
	if old, err := exec.LookPath("codex"); err == nil {
		resolved, err := filepath.EvalSymlinks(old)
		if err != nil || !strings.HasPrefix(resolved, root+string(os.PathSeparator)) {
			npm, e := exec.LookPath("npm")
			if e != nil {
				return "", errors.New("现有 Codex 由其他方式安装，请使用原安装方式更新")
			}
			rootCmd := exec.CommandContext(ctx, npm, "root", "-g")
			out, e := rootCmd.Output()
			npmRoot, rootErr := filepath.EvalSymlinks(strings.TrimSpace(string(out)))
			if e != nil || rootErr != nil || !strings.HasPrefix(resolved, filepath.Join(npmRoot, "@openai", "codex")+string(os.PathSeparator)) {
				return "", errors.New("现有 Codex 由其他方式安装，请使用原安装方式更新")
			}
			update := exec.CommandContext(ctx, npm, "install", "-g", "@openai/codex@latest", "--registry=https://registry.npmmirror.com")
			if output, e := update.CombinedOutput(); e != nil {
				_ = output
				return "", errors.New("npm 更新 Codex 失败，请检查节点网络和安装权限")
			}
			version, e := exec.CommandContext(ctx, old, "--version").Output()
			if e != nil || !strings.HasPrefix(strings.TrimSpace(string(version)), "codex-cli ") {
				return "", errors.New("Codex 更新后版本验证失败")
			}
			return strings.TrimPrefix(strings.TrimSpace(string(version)), "codex-cli "), nil
		}
	} else if _, err := os.Lstat(link); err == nil {
		return "", errors.New("Codex 安装位置已被其他文件占用")
	}
	client := &http.Client{Timeout: 180 * time.Second}
	registry := "https://registry.npmmirror.com"
	get := func(address string, out any) error {
		req, e := http.NewRequestWithContext(ctx, "GET", address, nil)
		if e != nil {
			return e
		}
		res, e := client.Do(req)
		if e != nil {
			return e
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return fmt.Errorf("镜像站返回 HTTP %d", res.StatusCode)
		}
		return json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(out)
	}
	var latest, platform codexPackage
	if err = get(registry+"/@openai%2fcodex/latest", &latest); err != nil {
		return "", fmt.Errorf("读取 Codex 版本失败：%w", err)
	}
	if !codexVersionPattern.MatchString(latest.Version) {
		return "", errors.New("镜像站返回的 Codex 版本无效")
	}
	if err = get(registry+"/@openai%2fcodex/"+latest.Version+"-linux-"+arch, &platform); err != nil {
		return "", fmt.Errorf("读取 Codex 安装包失败：%w", err)
	}
	u, err := url.Parse(platform.Dist.Tarball)
	if err != nil || u.Scheme != "https" || u.Host != "registry.npmmirror.com" {
		return "", errors.New("镜像站返回了无效的安装包地址")
	}
	hash, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(platform.Dist.Integrity, "sha512-"))
	if err != nil || len(hash) != sha512.Size || !strings.HasPrefix(platform.Dist.Integrity, "sha512-") {
		return "", errors.New("Codex 安装包校验信息无效")
	}
	if err = os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(root, ".install-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	req, err := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	if err != nil {
		return "", err
	}
	res, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("下载 Codex 失败：%w", err)
	}
	if res.StatusCode != 200 {
		res.Body.Close()
		return "", fmt.Errorf("下载 Codex 失败，HTTP %d", res.StatusCode)
	}
	archive, err := os.Create(filepath.Join(tmp, "package.tgz"))
	if err != nil {
		res.Body.Close()
		return "", err
	}
	hasher := sha512.New()
	n, copyErr := io.Copy(io.MultiWriter(archive, hasher), io.LimitReader(res.Body, 512<<20+1))
	res.Body.Close()
	closeErr := archive.Close()
	if copyErr != nil || closeErr != nil || n > 512<<20 || !strings.EqualFold(fmt.Sprintf("%x", hasher.Sum(nil)), fmt.Sprintf("%x", hash)) {
		return "", errors.New("下载的 Codex 安装包不完整或校验失败")
	}
	archive, err = os.Open(filepath.Join(tmp, "package.tgz"))
	if err != nil {
		return "", err
	}
	defer archive.Close()
	z, err := gzip.NewReader(archive)
	if err != nil {
		return "", err
	}
	defer z.Close()
	tr := tar.NewReader(z)
	prefix := "package/vendor/" + triplet + "/"
	stage := filepath.Join(tmp, "vendor")
	for {
		h, e := tr.Next()
		if e == io.EOF {
			break
		}
		if e != nil {
			return "", e
		}
		if !strings.HasPrefix(h.Name, prefix) {
			continue
		}
		rel := strings.TrimPrefix(h.Name, prefix)
		clean := filepath.Clean(rel)
		if clean == "." {
			continue
		}
		if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
			return "", errors.New("安装包路径无效")
		}
		dest := filepath.Join(stage, clean)
		switch h.Typeflag {
		case tar.TypeDir:
			if err = os.MkdirAll(dest, 0755); err != nil {
				return "", err
			}
		case tar.TypeReg, tar.TypeRegA:
			if h.Size < 0 || h.Size > 1024<<20 {
				return "", errors.New("安装包文件过大")
			}
			if err = os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
				return "", err
			}
			f, e := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, os.FileMode(h.Mode)&0755)
			if e != nil {
				return "", e
			}
			_, e = io.Copy(f, tr)
			closeErr := f.Close()
			if e != nil {
				return "", e
			}
			if closeErr != nil {
				return "", closeErr
			}
		default:
			return "", errors.New("安装包包含不支持的文件")
		}
	}
	binary := filepath.Join(stage, "bin", "codex")
	check := exec.CommandContext(ctx, binary, "--version")
	out, err := check.Output()
	if err != nil || strings.TrimSpace(string(out)) != "codex-cli "+latest.Version {
		return "", errors.New("安装包版本验证失败")
	}
	dest := filepath.Join(root, latest.Version)
	if _, err = os.Stat(dest); os.IsNotExist(err) {
		if err = os.Rename(stage, dest); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	if err = os.MkdirAll(filepath.Dir(link), 0755); err != nil {
		return "", err
	}
	newLink := filepath.Join(tmp, "codex")
	if err = os.Symlink(filepath.Join(dest, "bin", "codex"), newLink); err != nil {
		return "", err
	}
	if err = os.Rename(newLink, link); err != nil {
		return "", err
	}
	return latest.Version, nil
}
