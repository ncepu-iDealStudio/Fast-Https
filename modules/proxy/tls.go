package proxy

import (
	"crypto/tls"
	"crypto/x509"
	"fast-https/config"
	"fast-https/infra/logging"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

type cachedCAPool struct {
	modTime time.Time
	size    int64
	pool    *x509.CertPool
}

var (
	caCacheMu           sync.RWMutex
	caCache             = map[string]cachedCAPool{}
	insecureUpstreamLog sync.Map
)

// upstreamServerName 计算连接上游时使用的 SNI 与主机名校验目标：
// 优先使用 proxy_ssl.server_name，未配置时从归一化地址拆出主机名。
func upstreamServerName(addr string, sslCfg config.ProxySSL) string {
	if sni := strings.TrimSpace(sslCfg.ServerName); sni != "" {
		return sni
	}
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return strings.Trim(host, "[]")
	}
	return strings.Trim(addr, "[]")
}

// upstreamPoolKey 生成连接池分桶键。
// HTTP 与 HTTPS、以及不同 TLS 校验策略必须隔离分桶，防止跳过校验建立的连接
// 被严格校验的 location 复用而绕过证书检查。
func upstreamPoolKey(addr string, proxyType int, sslCfg config.ProxySSL) string {
	if proxyType != int(config.PROXY_HTTPS) {
		return "http|" + addr
	}
	return "https|" + addr +
		"|sni=" + upstreamServerName(addr, sslCfg) +
		"|ca=" + strings.TrimSpace(sslCfg.CA) +
		"|insecure=" + strconv.FormatBool(sslCfg.InsecureSkipVerify)
}

// buildUpstreamTLSConfig 构造反向代理连接 HTTPS 上游的 tls.Config。
// 默认严格校验证书链、有效期与主机名；仅当显式配置 insecure_skip_verify 时跳过。
func buildUpstreamTLSConfig(addr string, sslCfg config.ProxySSL) (*tls.Config, error) {
	if sslCfg.InsecureSkipVerify {
		if _, warned := insecureUpstreamLog.LoadOrStore(addr, struct{}{}); !warned {
			logging.ConsoleLog.Warn().
				Str("upstream", addr).
				Msg("proxy_ssl.insecure_skip_verify is enabled; upstream TLS certificate verification is disabled")
		}
	}
	cfg := &tls.Config{
		MinVersion:         tls.VersionTLS12,
		ServerName:         upstreamServerName(addr, sslCfg),
		InsecureSkipVerify: sslCfg.InsecureSkipVerify,
	}
	caPath := strings.TrimSpace(sslCfg.CA)
	if caPath != "" && !sslCfg.InsecureSkipVerify {
		pool, err := loadUpstreamCAPool(caPath)
		if err != nil {
			return nil, err
		}
		cfg.RootCAs = pool
	}
	return cfg, nil
}

// loadUpstreamCAPool 读取并缓存自定义 CA 信任池。
// 以文件 mtime 和 size 作为失效依据，既避免每次建连重复解析 PEM，
// 也能在证书文件原地替换后自动重新加载。
func loadUpstreamCAPool(path string) (*x509.CertPool, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("stat upstream ca %s: %w", path, err)
	}

	caCacheMu.RLock()
	if entry, ok := caCache[path]; ok && entry.modTime.Equal(info.ModTime()) && entry.size == info.Size() {
		caCacheMu.RUnlock()
		return entry.pool, nil
	}
	caCacheMu.RUnlock()

	pemBytes, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read upstream ca %s: %w", path, err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pemBytes) {
		return nil, fmt.Errorf("upstream ca %s contains no valid PEM certificate", path)
	}

	caCacheMu.Lock()
	caCache[path] = cachedCAPool{
		modTime: info.ModTime(),
		size:    info.Size(),
		pool:    pool,
	}
	caCacheMu.Unlock()
	return pool, nil
}
