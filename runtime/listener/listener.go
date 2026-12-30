// Package listener 管理 TCP/TLS 监听、证书加载与监听重载。
package listener

import (
	"context"
	"crypto/tls"
	"fast-https/config"
	"fast-https/infra/logging"
	"net"
	"net/netip"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// donmain cert and key
type SSLkv struct {
	SslKey   string
	SslValue string
}

type Try struct {
	UriRe *regexp.Regexp
	Files []string
	Next  string
}

// struct like confgure "location"
type ListenCfg struct {
	ID         int
	SSL        SSLkv
	ServerName string
	// Aliases 是 server_name 多域名写法下除主域名外的其他域名（含端口后缀），
	// 与 ServerName 指向同一组 locations。单域名配置为空切片。
	Aliases []string
	// ExtraCerts 是多域名 server 块除主域名证书外的其他域名证书路径，
	// loadCerts 会把 SSL 与 ExtraCerts 全部加载，SNI 按域名匹配。
	ExtraCerts []SSLkv
	Path       string
	PathRe     *regexp.Regexp
	Trys       []Try

	// 10 is dev mod
	Type      uint16 // 0 1 2 3 4
	ProxyAddr string
	// ProxyPassPath 是 proxy_pass 的 URI 部分；非空时替换命中的 location 前缀。
	ProxyPassPath string
	// ProxyPeers 多于一个时按轮询选路。空切片表示只有 ProxyAddr。
	ProxyPeers             []string
	ProxySetHeader         []config.Header
	ProxySSL               config.ProxySSL
	ProxyUpstream          config.ProxyUpstream
	ProxyCache             string
	ProxyConnectTimeout    int
	ProxyReadTimeout       int
	ProxySendTimeout       int
	ProxyBufferingDisabled bool
	AppFireWall            []string
	ReWrite        string
	ReWriteStatus  int
	ReWriteMode    string

	Limit config.PathLimit
	Auth  config.PathAuth

	StaticRoot string
	// SymlinkPolicy 是站点根的符号链接策略，静态层只关心 reject。
	SymlinkPolicy string
	StaticIndex   []string
	Zip           uint16
	// ZipMinLength 是压缩阈值（字节），0 表示不限制。
	ZipMinLength int
	// ZipSkipTypes 是跳过压缩的 MIME 类型；空时用 static 包的内置清单。
	ZipSkipTypes  []string
	ErrorNotFound string
	ErrorProxy    string

	// AllowMethods 非空时限定该 location 允许的 HTTP 方法，越界返回 405。
	AllowMethods []string

	// 全局 proxy 段的构建期快照。请求路径直接读这些字段，
	// reload 时随整个 Cfg 快照一起替换。
	ForwardedForMaxHops int
	TrustedProxies      []netip.Prefix
	PreserveHost        bool
	UpstreamTimeout     time.Duration
}

// EffectiveConnectTimeout 返回该 location 建立上游连接（含 TLS 握手）的超时。
func (c *ListenCfg) EffectiveConnectTimeout() time.Duration {
	if c != nil && c.ProxyConnectTimeout > 0 {
		return time.Duration(c.ProxyConnectTimeout) * time.Second
	}
	return c.fallbackUpstreamTimeout()
}

// EffectiveReadTimeout 返回该 location 读取上游响应的单次读空闲超时。
func (c *ListenCfg) EffectiveReadTimeout() time.Duration {
	if c != nil && c.ProxyReadTimeout > 0 {
		return time.Duration(c.ProxyReadTimeout) * time.Second
	}
	return c.fallbackUpstreamTimeout()
}

// EffectiveSendTimeout 返回该 location 向外写入上游请求的单次写超时。
func (c *ListenCfg) EffectiveSendTimeout() time.Duration {
	if c != nil && c.ProxySendTimeout > 0 {
		return time.Duration(c.ProxySendTimeout) * time.Second
	}
	return c.fallbackUpstreamTimeout()
}

func (c *ListenCfg) fallbackUpstreamTimeout() time.Duration {
	if c != nil && c.UpstreamTimeout > 0 {
		return c.UpstreamTimeout
	}
	return config.Current().Proxy.UpstreamTimeoutDuration()
}

// listenerSnapshot 是请求路径读取的配置快照。
// reload 热更新时整体替换快照指针，在途连接读到的永远是完整的
// 新配置或完整的旧配置，而不是正在被改写的字段。
type listenerSnapshot struct {
	HostMap map[string][]ListenCfg
	Cfg     []ListenCfg
}

// LisType 标识端口级监听协议模式（注意与 location 级 config.PROXY_TCP 等 PathType 区分）。
const (
	LisTypeHTTP uint8 = 0
	LisTypeTLS  uint8 = 1
	LisTypeTCP  uint8 = 2
	LisTypeH2   uint8 = 10
)

// one listen port arg
type Listener struct {
	// HostMap/Cfg 是构造期工作字段，由启动与 reload 协程填写；
	// 请求路径读取请使用 Hosts()/Cfgs()，它们走发布的快照。
	HostMap map[string]([]ListenCfg)
	Cfg     []ListenCfg
	Lfd     net.Listener
	Port    string
	LisType uint8

	Ctx    context.Context
	Cancel context.CancelFunc

	// alpnACMESnapshot 记录建立这个 TLS 监听器时是否通告 acme-tls/1。
	// tls.Config 建好后 NextProtos 改不了，reload 只能靠它判断要不要
	// 重建这一个端口（ACME 开关 tls-alpn-01 时会翻转）。
	alpnACMESnapshot bool

	certs *certSet
	cur   atomic.Pointer[listenerSnapshot]

	// inflight 是该端口正在处理的请求数，供 reload 日志标注受影响范围。
	inflight atomic.Int64
}

// publish 把构造好的 Cfg/HostMap 发布为请求路径可见的快照。
func (l *Listener) publish() {
	l.cur.Store(&listenerSnapshot{HostMap: l.HostMap, Cfg: l.Cfg})
}

// openListener 建立该端口的 socket。ssl 端口同时记录建 tls.Config 时的
// ALPN 通告位，reload 据此判断是否需要重建（NextProtos 建好后改不了）。
func (l *Listener) openListener() {
	if err := l.tryOpenListener(); err != nil {
		logging.ConsoleLog.Fatal().Msgf("Error listen: %v", err)
	}
}

// tryOpenListener 尝试建立该端口的 socket，失败时返回 error 而不退出进程，
// 供 reload 热更新路径保持旧监听器不断服。
func (l *Listener) tryOpenListener() error {
	if l.LisType == LisTypeTLS || l.LisType == LisTypeH2 {
		l.certs = newCertSet()
		l.alpnACMESnapshot = TLSALPNEnabled()
		lfd, err := tryListenSsl(BindHost+":"+l.Port, l.certs, l.Cfg, l.LisType == LisTypeH2, true)
		if err != nil {
			return err
		}
		l.Lfd = lfd
		return nil
	}
	l.alpnACMESnapshot = false
	lfd, err := tryListenTcp(BindHost+":"+l.Port, true)
	if err != nil {
		return err
	}
	l.Lfd = lfd
	return nil
}

// needsRebuild 报告该端口是否必须换一个监听器，而不是只热更新配置。
// 两种情况要换：监听类型变了；TLS 端口的 ALPN 通告位变了——
// NextProtos 在建 tls.Config 时就固定，之后改不了。
func (l *Listener) needsRebuild(next *Listener) bool {
	if l.LisType != next.LisType {
		return true
	}
	// 纯 HTTP/TCP 端口的 NextProtos 不受 acme-tls/1 影响，
	// 不能因为 ACME 打开了 tls-alpn-01 就把 80 端口也重建一遍。
	if l.LisType != LisTypeTLS && l.LisType != LisTypeH2 {
		return false
	}
	return l.alpnACMESnapshot != TLSALPNEnabled()
}

// updateCfg 热更新监听器配置并发布给请求路径。
// 只允许启动与 reload 协程调用；在途连接通过快照读到完整的新配置。
func (l *Listener) updateCfg(cfg []ListenCfg, hostMap map[string][]ListenCfg) {
	l.Cfg = cfg
	l.HostMap = hostMap
	l.publish()
}

// Hosts 返回请求路由用的 server_name -> locations 映射。
// 手工构造、未经 publish 的 Listener（测试场景）回退读 HostMap 字段。
func (l *Listener) Hosts() map[string][]ListenCfg {
	if s := l.cur.Load(); s != nil {
		return s.HostMap
	}
	return l.HostMap
}

// Cfgs 返回该端口全部 location 配置。回退规则同 Hosts。
func (l *Listener) Cfgs() []ListenCfg {
	if s := l.cur.Load(); s != nil {
		return s.Cfg
	}
	return l.Cfg
}

// DefaultHosts 返回该端口第一个 server 块的 locations，对应 nginx 的
// default_server：Host 不匹配任何 server_name 时用它，否则用 IP 或
// 别名访问会整站 404。Cfg 按配置顺序追加，首项即第一个 server 块。
func (l *Listener) DefaultHosts() []ListenCfg {
	if s := l.cur.Load(); s != nil {
		if len(s.Cfg) == 0 {
			return nil
		}
		return s.HostMap[s.Cfg[0].ServerName]
	}
	if len(l.Cfg) == 0 {
		return nil
	}
	return l.HostMap[l.Cfg[0].ServerName]
}

// BeginRequest 标记该端口上一条请求开始处理。
// reload 关闭或更新端口时读 InflightRequests，把受影响的请求数写进日志。
func (l *Listener) BeginRequest() { l.inflight.Add(1) }

// EndRequest 标记一条请求处理结束，与 BeginRequest 成对调用。
func (l *Listener) EndRequest() { l.inflight.Add(-1) }

// InflightRequests 返回该端口正在处理的请求数。
// 只统计走 EventHandler 的 HTTP 请求（h1 每个请求、h2 每个流），
// websocket/tcp 隧道属于长连接，不计入。
func (l *Listener) InflightRequests() int64 { return l.inflight.Load() }

// GLisinfos 是当前进程的监听器表。启动与 reload 写入，请求路径与
// 证书热替换（控制面签发证书后）读取，所以读写都走 lisMu：
// 读方拿一份快照，避免在 reload 替换切片时读到半截状态。
var (
	GLisinfos []*Listener
	lisMu     sync.RWMutex
)

// SnapshotListeners 返回当前监听器表的副本。
func SnapshotListeners() []*Listener {
	lisMu.RLock()
	defer lisMu.RUnlock()
	return append([]*Listener(nil), GLisinfos...)
}

func setListeners(list []*Listener) {
	lisMu.Lock()
	GLisinfos = list
	lisMu.Unlock()
}

func FindPorts() []string {
	var Ports []string
	for _, each := range config.Current().Servers {
		arr := strings.Split(each.Listen, " ")
		if !slices.Contains(Ports, arr[0]) {
			Ports = append(Ports, arr[0])
		}
	}
	return Ports
}

func FindOldPorts() []string {
	var Ports []string
	// 走快照而不是直接读 GLisinfos：reload 会替换监听器表，
	// 这里与证书热替换等读取方并发，不能读半截切片。
	for _, item := range SnapshotListeners() {
		if !slices.Contains(Ports, item.Port) {
			Ports = append(Ports, item.Port)
		} else {
			logging.ConsoleLog.Error().Str("port", item.Port).Msg("duplicate active listener port detected; deduplicating")
		}
	}
	return Ports
}

// sort confgure form "listen"
// fill port and listen type
func SortByPort(lisInfos *[]*Listener) {
	byPort := make(map[string]*Listener)
	for _, each := range config.Current().Servers {
		arr := strings.Split(each.Listen, " ")
		port := arr[0]
		lisType := listenTypeOf(each.Listen)
		if existing, ok := byPort[port]; ok {
			// 同端口多 server 块：任一 ssl 站点启用 h2 时升级端口为 h2。
			if existing.LisType == LisTypeTLS && lisType == LisTypeH2 {
				existing.LisType = LisTypeH2
			}
			continue
		}
		lis_temp := &Listener{
			HostMap: make(map[string][]ListenCfg),
			Port:    port,
			LisType: lisType,
		}
		byPort[port] = lis_temp
		*lisInfos = append(*lisInfos, lis_temp)
	}
}

func SortBySpecificPorts(ports []string, lisInfos *[]*Listener) {
	for _, port := range ports {
		var lis *Listener
		for _, each := range config.Current().Servers { // new config
			if port != strings.Split(each.Listen, " ")[0] {
				continue
			}
			lisType := listenTypeOf(each.Listen)
			if lis == nil {
				lis = &Listener{
					HostMap: make(map[string][]ListenCfg),
					Port:    port,
					LisType: lisType,
				}
				*lisInfos = append(*lisInfos, lis)
			} else if lis.LisType == LisTypeTLS && lisType == LisTypeH2 {
				lis.LisType = LisTypeH2
			}
		}
	}
}

func listenTypeOf(listen string) uint8 {
	var hasSSL, hasH2, hasTCP bool
	fields := strings.Fields(listen)
	if len(fields) > 1 {
		for _, tok := range fields[1:] {
			switch strings.ToLower(tok) {
			case "ssl":
				hasSSL = true
			case "h2":
				hasH2 = true
			case "tcp":
				hasTCP = true
			}
		}
	}
	if hasSSL {
		if hasH2 {
			return LisTypeH2
		}
		return LisTypeTLS
	}
	if hasTCP {
		return LisTypeTCP
	}
	return LisTypeHTTP
}

// sort configure from "path"
func processListenData(lisInfos *[]*Listener) {
	Id := 0
	// 一次取快照：Servers 与 Proxy 必须来自同一份配置，
	// 否则 reload 恰好在此处换快照时会拼出「新路由 + 旧 XFF 策略」。
	cur := config.Current()
	proxy := cur.Proxy
	for _, server := range cur.Servers {
		listen := strings.Split(server.Listen, " ")[0]
		for _, paths := range server.Path {

			for _, eachlisten := range *lisInfos {
				if eachlisten.Port != listen {
					continue
				}
				data := ListenCfg{}
				data.ID = Id
				data.Path = paths.PathName
				data.PathRe = regexp.MustCompile(paths.PathName)
				for _, item := range paths.Trys {
					try := Try{
						UriRe: regexp.MustCompile(item.Uri),
						Files: item.Files,
						Next:  item.Next,
					}
					data.Trys = append(data.Trys, try)
				}
				// 多域名支持：server_name 允许空格分隔多个域名（nginx 风格）。
				// ServerName 保留第一个域名（主域名），其余域名进 Aliases，
				// processEachPort 会把所有域名都注册到 HostMap。
				names := server.ServerNames()
				if len(names) == 0 {
					names = []string{""}
				}
				data.ServerName = strings.ToLower(names[0]) + ":" + eachlisten.Port
				for _, alias := range names[1:] {
					data.Aliases = append(data.Aliases, strings.ToLower(alias)+":"+eachlisten.Port)
				}
				data.Type = paths.PathType
				data.ProxyAddr = paths.ProxyData
				data.ProxyPassPath = paths.ProxyPassPath
				data.ProxySetHeader = paths.ProxySetHeader
				data.ProxySSL = paths.ProxySSL
				data.ProxyUpstream = paths.ProxyUpstream
				data.ProxyPeers = append([]string(nil), paths.ProxyPeers...)
				data.AppFireWall = paths.AppFireWall
				data.Limit = paths.Limit
				data.Auth = paths.Auth
				data.StaticRoot = paths.Root
				data.SymlinkPolicy = paths.SymlinkPolicy
				data.StaticIndex = paths.Index
				data.ErrorNotFound = paths.ErrorNotFound
				data.ErrorProxy = paths.ErrorProxy
				sslCert, sslKey := server.SSLCertificate, server.SSLCertificateKey
				if sslCert == "" && sslKey == "" && (eachlisten.LisType == LisTypeTLS || eachlisten.LisType == LisTypeH2) {
					normPrimary := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(names[0]), "."))
					if normPrimary != "" {
						sslCert = filepath.Join(config.CERT_DIR, normPrimary) + ".pem"
						sslKey = filepath.Join(config.CERT_DIR, normPrimary) + "-key.pem"
					}
				}
				data.SSL = SSLkv{sslCert, sslKey}
				// 多域名：其余域名的证书按 config/cert/<domain>.pem 兜底路径加载，
				// ACME 每个域名分别申请一张证书，certPaths 也按此路径落盘。
				for _, alias := range names[1:] {
					normAlias := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(alias), "."))
					if normAlias == "" {
						continue
					}
					data.ExtraCerts = append(data.ExtraCerts, SSLkv{
						SslKey:   filepath.Join(config.CERT_DIR, normAlias) + ".pem",
						SslValue: filepath.Join(config.CERT_DIR, normAlias) + "-key.pem",
					})
				}
				data.Zip = paths.Zip
				data.ZipMinLength = paths.ZipMinLength
				data.ZipSkipTypes = paths.ZipSkipTypes
				data.ReWrite = paths.Rewrite
				data.ReWriteStatus = paths.RewriteStatus
				data.ReWriteMode = paths.RewriteMode
				data.ProxyCache = paths.ProxyCache
				data.ProxyConnectTimeout = paths.ProxyConnectTimeout
				data.ProxyReadTimeout = paths.ProxyReadTimeout
				data.ProxySendTimeout = paths.ProxySendTimeout
				data.ProxyBufferingDisabled = paths.ProxyBufferingDisabled
				data.AllowMethods = paths.AllowMethods
				data.ForwardedForMaxHops = proxy.ForwardedForMaxHops
				data.TrustedProxies = proxy.TrustedPrefixes
				data.PreserveHost = proxy.PreserveHost
				data.UpstreamTimeout = proxy.UpstreamTimeoutDuration()
				eachlisten.Cfg = append(eachlisten.Cfg, data)
				Id = Id + 1
			}
		}
	}
}

func processHostMap(lisInfos *[]*Listener) {
	for _, eachPort := range *lisInfos {
		processEachPort(eachPort)
	}
}

func processEachPort(lisPort *Listener) {
	var nameArray []string
	for _, item := range lisPort.Cfg {
		if !slices.Contains(nameArray, item.ServerName) {
			nameArray = append(nameArray, item.ServerName)
		}
	}
	for _, name := range nameArray {
		var tempListenCfgArray []ListenCfg
		for _, item := range lisPort.Cfg {
			if name == item.ServerName {
				tempListenCfgArray = append(tempListenCfgArray, item)
			}
		}
		lisPort.HostMap[name] = tempListenCfgArray
		// 多域名：把该 server 块的所有别名也注册到 HostMap，
		// 指向同一组 locations，hostCfgs 查询时无需感知别名。
		for _, cfgItem := range tempListenCfgArray {
			for _, alias := range cfgItem.Aliases {
				lisPort.HostMap[alias] = tempListenCfgArray
			}
		}
	}
}

// listen some ports
func ListenWithCfg() []*Listener {
	var CurrLisinfos []*Listener
	SortByPort(&CurrLisinfos)
	processListenData(&CurrLisinfos)
	processHostMap(&CurrLisinfos)

	for _, each := range CurrLisinfos {
		each.openListener()
		each.replaceCtx()
	}

	setListeners(CurrLisinfos)
	return CurrLisinfos
}

/*
	func comparePorts(curr_ports, new_ports []string) (added, removed, common []string) {
		// Create a map to store the current set of ports
		currPortsMap := make(map[string]struct{})
		for _, port := range curr_ports {
			currPortsMap[port] = struct{}{}
		}

		// Create a map to store the new set of ports
		newPortsMap := make(map[string]struct{})
		for _, port := range new_ports {
			newPortsMap[port] = struct{}{}
		}

		// Find the added ports
		for port := range newPortsMap {
			if _, found := currPortsMap[port]; !found {
				added = append(added, port)
			}
		}

		// Find the removed ports
		for port := range currPortsMap {
			if _, found := newPortsMap[port]; !found {
				removed = append(removed, port)
			} else {
				// If the port exists in both sets, add it to the common slice
				common = append(common, port)
			}
		}

		return added, removed, common
	}
*/
func comparePorts(curr_ports, new_ports []string) (added, removed, common []string) {
	// Find the added ports
	for _, newPort := range new_ports {
		found := false
		for _, currPort := range curr_ports {
			if newPort == currPort {
				found = true
				break
			}
		}
		if !found {
			added = append(added, newPort)
		}
	}

	// Find the removed ports and common ports
	for _, currPort := range curr_ports {
		found := false
		for _, newPort := range new_ports {
			if currPort == newPort {
				found = true
				common = append(common, currPort)
				break
			}
		}
		if !found {
			removed = append(removed, currPort)
		}
	}

	return added, removed, common
}

func tryListenTcp(laddr string, reuse bool) (net.Listener, error) {
	logging.PrintInfo("Listen ", laddr)

	if reuse {
		cfg := net.ListenConfig{
			Control: ReuseCallBack,
		}
		return withTraffic(cfg.Listen(context.Background(), "tcp", laddr))
	}
	return withTraffic(net.Listen("tcp", laddr))
}

func withTraffic(l net.Listener, err error) (net.Listener, error) {
	if err != nil {
		return nil, err
	}
	return trafficListener{l}, nil
}

// ssl listen
//
// h2 为真时才会在 ALPN 中通告 "h2"：不含 h2 的 ssl 端口必须保持纯 HTTP/1.1，
// 否则客户端可能协商到 h2，却被 HTTP/1.1 解析器处理。
func listenSsl(laddr string, certs *certSet, lisdata []ListenCfg, h2 bool, reuse bool) net.Listener {
	listener, err := tryListenSsl(laddr, certs, lisdata, h2, reuse)
	if err != nil {
		logging.ConsoleLog.Fatal().Msgf("Error listen: %v", err)
	}
	return listener
}

func tryListenSsl(laddr string, certs *certSet, lisdata []ListenCfg, h2 bool, reuse bool) (net.Listener, error) {
	if certs == nil {
		certs = newCertSet()
	}
	if err := certs.replace(lisdata); err != nil {
		logging.ConsoleLog.Error().Msgf("Error load cert for %s: %s", laddr, err.Error())
		return nil, err
	}
	logging.ConsoleLog.Info().Msgf("Automatically load certificate for %s", laddr)

	certs.publishTLSConfig(h2)
	// 每次新握手取最新快照，已有连接不受热重载影响。
	tlsConfig := &tls.Config{GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
		return certs.handshake.Load(), nil
	}}

	tcpListener, err := tryListenTcp(laddr, reuse)
	if err != nil {
		return nil, err
	}

	// 在TCP监听器上叠加TLS
	listener := tls.NewListener(tcpListener, tlsConfig)

	return listener, nil
}

func (certs *certSet) publishTLSConfig(h2 bool) {
	tlsConfig := &tls.Config{
		GetCertificate: certs.get,
		Time:           time.Now,
	}
	config.Current().TLS.ApplyToTLSConfig(tlsConfig)
	// 只在启用 h2 的端口通告 "h2"；纯 ssl（非 h2）端口绝不能把 "h2" 放进 NextProtos。
	// 同时：只要注册了 ACME TLS-ALPN-01 挑战证书来源，纯 ssl 端口也必须并列通告 "http/1.1"，
	// 否则服务端 NextProtos 仅含 "acme-tls/1"（非空），会导致携带 ["h2", "http/1.1"] 的普通客户端因无交集握手失败。
	switch {
	case h2 && TLSALPNEnabled():
		tlsConfig.NextProtos = []string{"h2", "http/1.1", ACMEALPNProto}
	case h2:
		tlsConfig.NextProtos = []string{"h2", "http/1.1"}
	case TLSALPNEnabled():
		tlsConfig.NextProtos = []string{"http/1.1", ACMEALPNProto}
	}

	certs.handshake.Store(tlsConfig)
}
