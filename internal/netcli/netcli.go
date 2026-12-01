// Package netcli is the shared altserver API client used by the
// command-line tools (altroot's network backup, altbackup,
// altrestore): bearer-token HTTP plus the family's certificate
// fingerprint pinning for the server's self-signed default —
// --pin, a previously pinned fingerprint on file, or an
// interactive first-contact confirmation that then pins it.
package netcli

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/dengweiquan/altroot/internal/run"
)

// Client is one altserver connection.
type Client struct {
	Base  string
	Token string
	HC    *http.Client
	// MachineCode, when set, is reported to the server on every
	// request (X-Altroot-Machine-Code) so the server can record
	// which machine each client identity runs on. altclient sets
	// it from the local machine fingerprint; the secret itself
	// never leaves the machine. Legacy tools leave it empty and
	// are simply not covered by the suspected-clone flag.
	MachineCode string
}

// Do sends req with the bearer token attached.
func (c *Client) Do(req *http.Request) (*http.Response, error) {
	req.Header.Set("Authorization", "Bearer "+c.Token)
	if c.MachineCode != "" {
		req.Header.Set("X-Altroot-Machine-Code", c.MachineCode)
	}
	return c.HC.Do(req)
}

// NewRequest builds a request against the server base.
func (c *Client) NewRequest(method, path string, body io.Reader) (*http.Request, error) {
	return http.NewRequest(method, c.Base+path, body)
}

// APIError surfaces a non-2xx response, preferring the server's
// {"error": "..."} message.
func APIError(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &e) == nil && e.Error != "" {
		return fmt.Errorf("服务器返回 %d: %s", resp.StatusCode, e.Error)
	}
	return fmt.Errorf("服务器返回 %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
}

// Ping verifies the server answers and returns its version.
func (c *Client) Ping() (string, error) {
	req, err := c.NewRequest("GET", "/v1/ping", nil)
	if err != nil {
		return "", err
	}
	resp, err := c.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", APIError(resp)
	}
	var p struct {
		Version string `json:"version"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&p)
	return p.Version, nil
}

// DoJSON sends an optional JSON body and decodes a JSON response,
// converting non-2xx statuses via APIError.
func (c *Client) DoJSON(method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = strings.NewReader(string(raw))
	}
	req, err := c.NewRequest(method, path, body)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return APIError(resp)
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

func pinPath(hostport string) (string, error) {
	cfg, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	safe := strings.NewReplacer(":", "_", "/", "_").Replace(hostport)
	return filepath.Join(cfg, "altroot", "pins", safe+".sha256"), nil
}

func normalizeFP(s string) string {
	return strings.ToLower(strings.NewReplacer(":", "", " ", "").Replace(strings.TrimSpace(s)))
}

// Dial connects to an altserver and verifies it answers ping.
// For HTTPS with a certificate the system roots do not trust
// (the server's self-signed default), the leaf fingerprint must
// match pin, a previously pinned value, or an interactive
// confirmation (which then pins it). assumeYes forbids the
// interactive path.
func Dial(serverURL, token, pin string, insecure, assumeYes bool) (*Client, error) {
	u, err := url.Parse(strings.TrimSuffix(serverURL, "/"))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("服务器地址不合法: %q（形如 https://host:8443）", serverURL)
	}
	base := u.Scheme + "://" + u.Host
	cli := &Client{Base: base, Token: token, HC: &http.Client{}}
	if u.Scheme == "http" {
		run.Info("警告：使用明文 HTTP 连接 %s（令牌与备份内容不加密）", base)
		if _, err := cli.Ping(); err != nil {
			return nil, fmt.Errorf("连接服务器失败: %w", err)
		}
		return cli, nil
	}
	// HTTPS, system roots first.
	if _, err := cli.Ping(); err == nil {
		return cli, nil
	} else {
		var ua x509.UnknownAuthorityError
		var ci x509.CertificateInvalidError
		var hn x509.HostnameError
		if !errors.As(err, &ua) && !errors.As(err, &ci) && !errors.As(err, &hn) {
			return nil, fmt.Errorf("连接服务器失败: %w", err)
		}
	}
	// Probe with verification off to capture the leaf fingerprint.
	var leafDER []byte
	probe := &Client{Base: base, Token: token, HC: &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: true,
			VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
				if len(rawCerts) > 0 {
					leafDER = rawCerts[0]
				}
				return nil
			},
		},
	}}}
	if _, err := probe.Ping(); err != nil {
		return nil, fmt.Errorf("连接服务器失败: %w", err)
	}
	if len(leafDER) == 0 {
		return nil, fmt.Errorf("未能取得服务器证书")
	}
	sum := sha256.Sum256(leafDER)
	fp := hex.EncodeToString(sum[:])

	expected := normalizeFP(pin)
	if expected == "" {
		if pp, err := pinPath(u.Host); err == nil {
			if raw, err := os.ReadFile(pp); err == nil {
				expected = normalizeFP(string(raw))
			}
		}
	}
	switch {
	case expected != "":
		if expected != fp {
			return nil, fmt.Errorf("服务器证书指纹不匹配！\n  期望: %s\n  实际: %s\n可能遭遇中间人攻击，或服务器更换了证书。确认无误后：删除 pin 文件或改用 --pin 指定新指纹", expected, fp)
		}
	case insecure:
		run.Info("警告：--insecure 已开启，不校验服务器证书（指纹 %s）", fp)
		expected = fp
	case assumeYes:
		return nil, fmt.Errorf("首次连接自签证书服务器需确认指纹（-y 模式不能交互）：\n  服务器 %s 的证书 SHA-256 指纹: %s\n核对无误后用 --pin %s 重跑，或先交互运行一次完成确认", base, fp, fp)
	default:
		fmt.Printf(run.Tr("服务器 %s 使用自签证书，SHA-256 指纹:\n  %s\n"), base, fp)
		if !run.Confirm("ALTROOT_YES", "信任此指纹并保存？") {
			return nil, fmt.Errorf("用户未确认服务器指纹，已中止")
		}
		expected = fp
		if pp, err := pinPath(u.Host); err == nil {
			if err := os.MkdirAll(filepath.Dir(pp), 0o700); err == nil {
				_ = os.WriteFile(pp, []byte(fp+"\n"), 0o644)
				run.Info("指纹已保存到 %s", pp)
			}
		}
	}
	// Final client: enforce the fingerprint on every connection.
	cli.HC = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
		InsecureSkipVerify: true,
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if len(rawCerts) == 0 {
				return fmt.Errorf("服务器未提供证书")
			}
			s := sha256.Sum256(rawCerts[0])
			if hex.EncodeToString(s[:]) != expected {
				return fmt.Errorf("服务器证书指纹与钉住值不符")
			}
			return nil
		},
	}}}
	if _, err := cli.Ping(); err != nil {
		return nil, fmt.Errorf("连接服务器失败: %w", err)
	}
	return cli, nil
}
