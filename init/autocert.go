package init

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"fast-https/config"
	"fast-https/infra/logging"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// 本地 CA 的身份字段。旧实现把 CN 写成 "fast-https " + 一个写死的邮箱串，
// 浏览器证书查看器里颁发者显示成 "fast-https fast-https@ncepu.edu.cn"，
// 既重复也不像颁发机构。这里换成固定的可读名称。
const (
	localCAOrg = "fast-https"
	localCAOU  = "Local CA"
	localCACN  = "fast-https Local CA"
)

var (
	caCert *x509.Certificate
	caKey  crypto.PrivateKey

	// certRandReader 指向密码学随机源，单测可替换为故障读取器验证错误传播。
	certRandReader io.Reader = rand.Reader
)

// CertInit 生成缺失的本地 CA 与自签服务器证书，返回 error 而不是只往
// 错误日志写一行：装成发行版包后目录归 root 所有，普通用户直接跑 start
// 时写盘会失败，若在这里吞掉错误，用户只能看到后面那句莫名其妙的
// "ssl_certificate not found"。
func CertInit() error {
	// 证书与私钥目录收紧为 0700，避免其他本地用户遍历私钥目录。
	if err := os.MkdirAll(config.CERT_DIR, 0o700); err != nil {
		return fmt.Errorf("create certificate directory %s: %w", config.CERT_DIR, err)
	}
	if config.ROOT_CRT_KEY_DIR != config.CERT_DIR {
		if err := os.MkdirAll(config.ROOT_CRT_KEY_DIR, 0o700); err != nil {
			return fmt.Errorf("create CA key directory %s: %w", config.ROOT_CRT_KEY_DIR, err)
		}
	}
	// CA 证书写在站点根下（首页提供 root.crt 下载），首次启动那个目录
	// 可能还不存在，不建目录会写失败，随后 loadCa 读到空内容直接空指针崩溃。
	rootCrtPerm := os.FileMode(0o755)
	if config.ROOT_CRT_DIR == config.ROOT_CRT_KEY_DIR {
		rootCrtPerm = 0o700
	}
	if err := os.MkdirAll(config.ROOT_CRT_DIR, rootCrtPerm); err != nil {
		return fmt.Errorf("create CA directory %s: %w", config.ROOT_CRT_DIR, err)
	}

	// 旧版本把 CA 私钥和证书一起放在站点根下，静态服务能把 root.key 直接
	// 下载走。升级后就地搬走，避免重新签发 CA 让已经信任的证书失效。
	if err := migrateCaKey(); err != nil {
		return err
	}

	crtPath := filepath.Join(config.ROOT_CRT_DIR, config.ROOT_CRT_NAME) + ".crt"
	if _, err := os.Stat(crtPath); err != nil {
		if !os.IsNotExist(err) {
			return fmt.Errorf("stat CA certificate %s: %w", crtPath, err)
		}
		if err := newRoot(); err != nil {
			return err
		}
	}

	if err := loadCa(); err != nil {
		return err
	}

	for _, serverconfig := range config.Current().Servers {
		if serverconfig.ServerName == "" || !strings.Contains(serverconfig.Listen, "ssl") {
			continue
		}

		// 多域名：证书文件名用第一个域名（主域名），SAN 包含所有域名。
		primary := serverconfig.PrimaryServerName()
		if err := validateCertFileStem(primary); err != nil {
			return fmt.Errorf("invalid server_name %q for certificate file: %w", primary, err)
		}
		certfile := filepath.Join(config.CERT_DIR, primary) + ".pem"
		if _, err := os.Stat(certfile); err != nil {
			if !os.IsNotExist(err) {
				return fmt.Errorf("stat certificate %s: %w", certfile, err)
			}
			if err := newCert(serverconfig.ServerNames()); err != nil {
				return err
			}
			logging.PrintInfo(certfile, " created")
		}
	}

	return nil
}

// migrateCaKey 把旧版本留在站点根下的 CA 私钥搬到 CERT_DIR，
// 同一个文件系统内 rename，失败时保持原文件不动并返回错误。
// 若目标位置已存在私钥且 CA 证书也已存在，校验两者是否匹配，防止损坏/错配的私钥被静默沿用。
func migrateCaKey() error {
	return migrateCaKeyAt(config.ROOT_CRT_KEY_DIR, config.ROOT_CRT_DIR, config.ROOT_CRT_NAME)
}

func migrateCaKeyAt(keyDir, crtDir, rootName string) error {
	if keyDir == crtDir {
		return nil
	}

	oldKey := filepath.Join(crtDir, rootName) + ".key"
	newKey := filepath.Join(keyDir, rootName) + ".key"
	crtPath := filepath.Join(crtDir, rootName) + ".crt"

	if _, err := os.Stat(newKey); err == nil {
		if _, crtErr := os.Stat(crtPath); crtErr == nil {
			if err := verifyCAKeyMatchesCert(crtPath, newKey); err != nil {
				return fmt.Errorf("existing CA key %s does not match CA certificate %s: %w", newKey, crtPath, err)
			}
		} else if !os.IsNotExist(crtErr) {
			return fmt.Errorf("stat CA certificate %s: %w", crtPath, crtErr)
		}
		return nil
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("stat CA key %s: %w", newKey, err)
	}

	if _, err := os.Stat(oldKey); err != nil {
		if os.IsNotExist(err) {
			// 没有旧文件：首次启动由 newRoot 重新生成。
			return nil
		}
		return fmt.Errorf("stat legacy CA key %s: %w", oldKey, err)
	}
	if err := os.Rename(oldKey, newKey); err != nil {
		return fmt.Errorf("move CA key %s -> %s: %w", oldKey, newKey, err)
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(newKey, 0o600)
	}
	logging.PrintInfo("moved CA key out of the site root: ", newKey)
	return nil
}

func verifyCAKeyMatchesCert(crtPath, keyPath string) error {
	cert, err := readCACert(crtPath)
	if err != nil {
		return err
	}
	key, err := readCAKey(keyPath)
	if err != nil {
		return err
	}
	signer, ok := key.(crypto.Signer)
	if !ok {
		return errors.New("CA private key does not implement crypto.Signer")
	}
	eq, ok := cert.PublicKey.(interface{ Equal(crypto.PublicKey) bool })
	if !ok {
		return errors.New("CA certificate public key does not support equality check")
	}
	if !eq.Equal(signer.Public()) {
		return errors.New("public key mismatch")
	}
	return nil
}

func randomSerialNumber() (*big.Int, error) {
	// RFC 5280 §4.1.2.2：序列号必须为正整数，范围 [1, 2^128 - 1]。
	limit := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 128), big.NewInt(1))
	n, err := rand.Int(certRandReader, limit)
	if err != nil {
		return nil, fmt.Errorf("generate certificate serial number: %w", err)
	}
	return n.Add(n, big.NewInt(1)), nil
}

// caTemplate 是本地根 CA 的证书模板。抽成纯函数便于单测锁定身份字段，
// 避免再把用户名/邮箱拼进 CN。
func caTemplate(skid []byte) (*x509.Certificate, error) {
	serial, err := randomSerialNumber()
	if err != nil {
		return nil, err
	}
	return &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			Organization:       []string{localCAOrg},
			OrganizationalUnit: []string{localCAOU},
			CommonName:         localCACN,
		},
		SubjectKeyId: skid,
		NotBefore:    time.Now(),
		NotAfter:     time.Now().AddDate(10, 0, 0),
		KeyUsage:     x509.KeyUsageCertSign,

		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}, nil
}

// writeFileAtomic 使用“同目录临时文件 + 设权限 + fsync + rename”原子写盘，
// 避免半写文件或中途崩溃留下截断的私钥/证书。
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".fast-https-cert-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if runtime.GOOS != "windows" {
		if err := tmp.Chmod(perm); err != nil {
			_ = tmp.Close()
			return err
		}
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func newRoot() error {
	return newRootAt(config.ROOT_CRT_KEY_DIR, config.ROOT_CRT_DIR, config.ROOT_CRT_NAME)
}

func newRootAt(keyDir, crtDir, rootName string) error {
	priv, err := rsa.GenerateKey(certRandReader, 3072)
	if err != nil {
		return fmt.Errorf("generate CA key: %w", err)
	}
	pub := priv.Public()

	spkiASN1, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return fmt.Errorf("encode CA public key: %w", err)
	}
	var spki struct {
		Algorithm        pkix.AlgorithmIdentifier
		SubjectPublicKey asn1.BitString
	}
	if _, err := asn1.Unmarshal(spkiASN1, &spki); err != nil {
		return fmt.Errorf("decode CA public key: %w", err)
	}

	// RFC 7093 §2 Method 1：SHA-256 截断前 160 bit（20 字节）作为 SubjectKeyId，
	// 替代 SHA-1，避免静态安全扫描告警并保持 20 字节标准长度。
	sum := sha256.Sum256(spki.SubjectPublicKey.Bytes)
	skid := sum[:20]

	tpl, err := caTemplate(skid)
	if err != nil {
		return err
	}

	cert, err := x509.CreateCertificate(certRandReader, tpl, tpl, pub, priv)
	if err != nil {
		return fmt.Errorf("generate CA certificate: %w", err)
	}

	privDER, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return fmt.Errorf("encode CA key: %w", err)
	}

	keyPath := filepath.Join(keyDir, rootName) + ".key"
	crtPath := filepath.Join(crtDir, rootName) + ".crt"

	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privDER})
	crtPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert})

	if err := writeFileAtomic(keyPath, keyPEM, 0o600); err != nil {
		return fmt.Errorf("save CA key %s: %w", keyPath, err)
	}
	if err := writeFileAtomic(crtPath, crtPEM, 0o644); err != nil {
		// 证书落盘失败时清理已写入的私钥，防止留下不成对的孤立文件。
		_ = os.Remove(keyPath)
		return fmt.Errorf("save CA certificate %s: %w", crtPath, err)
	}

	logging.PrintInfo("Created a new local CA")
	return nil
}

func readCACert(crtPath string) (*x509.Certificate, error) {
	certPEMBlock, err := os.ReadFile(crtPath)
	if err != nil {
		return nil, fmt.Errorf("read CA certificate %s: %w", crtPath, err)
	}
	certDERBlock, _ := pem.Decode(certPEMBlock)
	if certDERBlock == nil || certDERBlock.Type != "CERTIFICATE" {
		return nil, fmt.Errorf("read CA certificate %s: unexpected content", crtPath)
	}
	cert, err := x509.ParseCertificate(certDERBlock.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse CA certificate %s: %w", crtPath, err)
	}
	return cert, nil
}

func readCAKey(keyPath string) (crypto.PrivateKey, error) {
	keyPEMBlock, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, fmt.Errorf("read CA key %s: %w", keyPath, err)
	}
	keyDERBlock, _ := pem.Decode(keyPEMBlock)
	if keyDERBlock == nil || keyDERBlock.Type != "PRIVATE KEY" {
		return nil, fmt.Errorf("read CA key %s: unexpected content", keyPath)
	}
	key, err := x509.ParsePKCS8PrivateKey(keyDERBlock.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse CA key %s: %w", keyPath, err)
	}
	return key, nil
}

// loadCa 读取本地 CA 证书与私钥。
// 读不出来就返回错误：调用方必须停下，不能带着 nil 的 caCert/caKey
// 继续签发证书（旧实现在这里会解引用空的 PEM 块直接 panic）。
func loadCa() error {
	crtPath := filepath.Join(config.ROOT_CRT_DIR, config.ROOT_CRT_NAME) + ".crt"
	cert, err := readCACert(crtPath)
	if err != nil {
		return err
	}

	keyPath := filepath.Join(config.ROOT_CRT_KEY_DIR, config.ROOT_CRT_NAME) + ".key"
	key, err := readCAKey(keyPath)
	if err != nil {
		return err
	}
	caCert = cert
	caKey = key
	return nil
}

// validateCertFileStem 确保证书文件主名不含路径分隔符或穿越片段，
// 防止恶意或错误配置的 server_name 将证书/私钥写到 CERT_DIR 之外。
func validateCertFileStem(stem string) error {
	s := strings.TrimSpace(stem)
	if s == "" {
		return errors.New("empty certificate host name")
	}
	if s == "." || s == ".." || strings.Contains(s, "..") {
		return fmt.Errorf("host %q contains path traversal sequence", stem)
	}
	if strings.ContainsAny(s, "/\\\x00") {
		return fmt.Errorf("host %q contains illegal path character", stem)
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == ' ' || r == '\t' {
			return fmt.Errorf("host %q contains whitespace or control character", stem)
		}
	}
	if filepath.Base(s) != s {
		return fmt.Errorf("host %q is not a single path segment", stem)
	}
	return nil
}

func isValidDNSName(name string) bool {
	if name == "" || len(name) > 253 {
		return false
	}
	if strings.ContainsAny(name, "/\\\x00 \t\r\n") {
		return false
	}
	n := strings.TrimSuffix(name, ".")
	if n == "" {
		return false
	}
	labels := strings.Split(n, ".")
	for i, label := range labels {
		if label == "" || len(label) > 63 {
			return false
		}
		// 允许首段通配符（如 *.example.com）
		if i == 0 && label == "*" {
			if len(labels) < 2 {
				return false
			}
			continue
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for j := 0; j < len(label); j++ {
			c := label[j]
			isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
			if !isAlphaNum && c != '-' && c != '_' {
				return false
			}
		}
	}
	return true
}

// normalizeCertHosts 校验、规范化并去重 SAN 主机列表，保持主域名在首位。
func normalizeCertHosts(hosts []string) ([]string, error) {
	if len(hosts) == 0 {
		return nil, errors.New("generate certificate: no host given")
	}
	out := make([]string, 0, len(hosts))
	seen := make(map[string]bool, len(hosts))
	for _, raw := range hosts {
		h := strings.TrimSpace(raw)
		if h == "" {
			return nil, errors.New("generate certificate: empty host in SAN list")
		}
		if strings.ContainsAny(h, "\x00\r\n") {
			return nil, fmt.Errorf("generate certificate: invalid control character in host %q", raw)
		}
		var canonical string
		if ip := net.ParseIP(h); ip != nil {
			canonical = ip.String()
		} else if email, err := mail.ParseAddress(h); err == nil && email.Address == h {
			canonical = strings.ToLower(h)
		} else if uriName, err := url.Parse(h); err == nil && uriName.Scheme != "" && uriName.Host != "" {
			canonical = h
		} else if isValidDNSName(h) {
			canonical = strings.ToLower(h)
		} else {
			return nil, fmt.Errorf("generate certificate: invalid SAN host %q", raw)
		}
		if seen[canonical] {
			continue
		}
		seen[canonical] = true
		out = append(out, canonical)
	}
	if len(out) == 0 {
		return nil, errors.New("generate certificate: no valid host given")
	}
	return out, nil
}

// leafTemplate 生成本地 CA 签发的服务器证书模板。
// Subject 必须带 CN：旧实现只写 SAN，浏览器证书查看器里「颁发给」是空的，
// 看起来像证书不完整。CN 取主域名，SAN 仍覆盖所有域名/IP/URI/邮箱。
func leafTemplate(hosts []string) (*x509.Certificate, error) {
	normalized, err := normalizeCertHosts(hosts)
	if err != nil {
		return nil, err
	}
	serial, err := randomSerialNumber()
	if err != nil {
		return nil, err
	}
	tpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			Organization: []string{localCAOrg},
			CommonName:   normalized[0],
		},
		NotBefore: time.Now(),
		NotAfter:  time.Now().AddDate(2, 3, 0),
		KeyUsage:  x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
	}

	for _, h := range normalized {
		if ip := net.ParseIP(h); ip != nil {
			tpl.IPAddresses = append(tpl.IPAddresses, ip)
		} else if email, err := mail.ParseAddress(h); err == nil && email.Address == h {
			tpl.EmailAddresses = append(tpl.EmailAddresses, h)
		} else if uriName, err := url.Parse(h); err == nil && uriName.Scheme != "" && uriName.Host != "" {
			tpl.URIs = append(tpl.URIs, uriName)
		} else {
			tpl.DNSNames = append(tpl.DNSNames, h)
		}
	}

	if len(tpl.IPAddresses) > 0 || len(tpl.DNSNames) > 0 || len(tpl.URIs) > 0 {
		tpl.ExtKeyUsage = append(tpl.ExtKeyUsage, x509.ExtKeyUsageServerAuth)
	}
	if len(tpl.EmailAddresses) > 0 {
		tpl.ExtKeyUsage = append(tpl.ExtKeyUsage, x509.ExtKeyUsageEmailProtection)
	}
	return tpl, nil
}

func newCert(hosts []string) error {
	if len(hosts) == 0 {
		return errors.New("generate certificate: no host given")
	}
	primary := strings.TrimSpace(hosts[0])
	if err := validateCertFileStem(primary); err != nil {
		return fmt.Errorf("generate certificate: %w", err)
	}

	tpl, err := leafTemplate(hosts)
	if err != nil {
		return err
	}

	priv, err := rsa.GenerateKey(certRandReader, 2048)
	if err != nil {
		return fmt.Errorf("generate certificate key: %w", err)
	}
	pub := priv.Public()

	cert, err := x509.CreateCertificate(certRandReader, tpl, caCert, pub, caKey)
	if err != nil {
		return fmt.Errorf("generate certificate for %s: %w", primary, err)
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert})

	privDER, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return fmt.Errorf("encode certificate key for %s: %w", primary, err)
	}

	privPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privDER})

	certPath := filepath.Join(config.CERT_DIR, primary) + ".pem"
	keyPath := filepath.Join(config.CERT_DIR, primary) + "-key.pem"

	if err := writeFileAtomic(certPath, certPEM, 0o644); err != nil {
		return fmt.Errorf("save certificate %s: %w", certPath, err)
	}
	if err := writeFileAtomic(keyPath, privPEM, 0o600); err != nil {
		_ = os.Remove(certPath)
		return fmt.Errorf("save certificate key %s: %w", keyPath, err)
	}

	return nil
}
