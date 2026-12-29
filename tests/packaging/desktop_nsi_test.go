package packaging

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestWindowsUninstallLeavesNoResidue 锁住两个 Windows 安装器的卸载语义，
// 目标是卸载后机器上不留残留：
//
//  1. 卸载段先确认本目录的可执行文件可替换——进程还占着
//     exe、日志与 pid 文件时 RMDir /r 删不掉它们，这是最常见的卸载残留；
//  2. 清掉桌面端的 WebView2 配置目录 %APPDATA%\fast-https-desktop.exe
//     （主题偏好、localStorage、缓存），不删的话卸载完还会留一个文件夹；
//  3. 开始菜单整组回收（*.lnk 通配，连用户后加的快捷方式一起删）。
//
// 桌面端安装器（desktop/build/windows/nsis/project.nsi）与主安装器
// （build/installer/windows/fast-https.nsi）都必须满足。
func TestWindowsUninstallLeavesNoResidue(t *testing.T) {
	cases := []struct {
		name    string
		rel     string
		section string // 卸载段起点（大小写随各模板现状）
		kills   []string
		del     string // 删除安装目录的那行（顺序锚点）
		webview string // WebView2 配置目录清理行
	}{
		{
			name:    "桌面端安装器",
			rel:     "desktop/build/windows/nsis/project.nsi",
			section: `Section "uninstall"`,
			kills: []string{
				`!insertmacro RequireIdle "$INSTDIR\${AGENT_EXE}"`,
				`!insertmacro RequireIdle "$INSTDIR\${MONITOR_EXE}"`,
				`!insertmacro RequireIdle "$INSTDIR\${PRODUCT_EXECUTABLE}"`,
				`!insertmacro RequireIdle "$INSTDIR\${SERVER_EXE}"`,
			},
			del:     `RMDir /r $INSTDIR`,
			webview: `RMDir /r "$AppData\${PRODUCT_EXECUTABLE}"`,
		},
		{
			name:    "主安装器",
			rel:     "build/installer/windows/fast-https.nsi",
			section: `Section "Uninstall"`,
			kills: []string{
				`!insertmacro RequireIdle "$INSTDIR\${AGENT_EXE}"`,
				`!insertmacro RequireIdle "$INSTDIR\${MONITOR_EXE}"`,
				`!insertmacro RequireIdle "$INSTDIR\${DESKTOP_EXE}"`,
				`!insertmacro RequireIdle "$INSTDIR\${APP_EXE}"`,
			},
			del:     `RMDir /r "$INSTDIR"`,
			webview: `RMDir /r "$AppData\${DESKTOP_EXE}"`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			nsi := readPkgFile(t, c.rel)
			if strings.Contains(nsi, "taskkill /") || !strings.Contains(nsi, "CreateFileW") {
				t.Fatal("安装与卸载只允许检查目标目录占用")
			}
			idx := strings.Index(nsi, c.section)
			if idx < 0 {
				t.Fatalf("%s 缺少卸载段 %s", c.rel, c.section)
			}
			section := nsi[idx:]

			delIdx := strings.Index(section, c.del)
			if delIdx < 0 {
				t.Fatalf("%s 卸载段没有删除安装目录的 %s", c.rel, c.del)
			}
			for _, kill := range c.kills {
				n := strings.Count(section, kill)
				if n != 1 {
					t.Errorf("%s 卸载段应恰好执行一次 %s，实际 %d 次", c.rel, kill, n)
				}
				at := strings.Index(section, kill)
				if at < 0 || at > delIdx {
					t.Errorf("%s 的 %s 必须在删除目录之前执行，否则被占用的文件删不掉", c.rel, kill)
				}
			}

			if !strings.Contains(section, c.webview) {
				t.Errorf("%s 卸载段应清理 WebView2 配置目录（%s）", c.rel, c.webview)
			}
			if !strings.Contains(section, `Delete "$SMPROGRAMS\`) || !strings.Contains(section, `*.lnk"`) {
				t.Errorf("%s 卸载段应通配回收开始菜单快捷方式（*.lnk）", c.rel)
			}
		})
	}
}

// TestSetupUsesCustomWizard 锁住「自绘向导 + 静默引擎」的接线：
// 交互模式由隐藏的向导宿主段弹 wizard.ps1（自绘 WPF 界面），向导点
// 「安装」后以 /S 静默调起同一 exe 执行安装段（引擎模式）；卸载经
// un.onInit 同样走 wizard.ps1 --uninstall。向导脚本缺失或接线断了，
// 用户就会退回没有任何界面的裸安装。
func TestSetupUsesCustomWizard(t *testing.T) {
	nsi := readPkgFile(t, "build/installer/windows/fast-https.nsi")
	for _, want := range []string{
		`File "/oname=wizard.ps1" "wizard.ps1"`,       // 向导脚本随包提供（安装段装进 $INSTDIR 供卸载用）
		`File "/oname=appicon.png"`,                   // 品牌图随向导提取
		`--self "$EXEPATH"`,                           // 向导知道引擎在哪（自身）
		`IfSilent oninit_done`,                        // /S 引擎模式跳过向导（.onInit 宿主）
		`start "" /min powershell`,                    // 无窗口拉起：ShellExecute 最小化启动
		`-WindowStyle Hidden`,                         // PS 自身窗口隐藏（无控制台黑窗）
		`--uninstall --self "$INSTDIR\uninstall.exe"`, // 卸载走向导确认页
		`powershell -NoProfile -STA`,                  // WPF 向导需要 STA
		`ShowInstDetails nevershow`,                   // 引擎界面彻底不可见（防「正在安装」窗口同屏）
	} {
		if !strings.Contains(nsi, want) {
			t.Errorf("fast-https.nsi 缺少自绘向导接线：%s", want)
		}
	}
	wizard := readPkgFile(t, "build/installer/windows/wizard.ps1")
	for _, want := range []string{
		"[switch]$SelfTest", // 无头自检：XAML 与命名元素可加载
		"$PreviewPng",       // 无头预览：调样式可截图
		"'/S'",              // 静默引擎契约：安装/卸载都以 /S 调起自身
		"-WorkingDirectory", // 装完启动应用时固定工作目录，避免锁住 dist/下载目录
	} {
		if !strings.Contains(wizard, want) {
			t.Errorf("wizard.ps1 缺少约定项：%s", want)
		}
	}
}

// TestWizardProtectsInstallParentDir 锁住安装目录的两个保护：
// 浏览选择时补 Fast-Https 子目录（避免把文件直接铺进 D:\SOFT，卸载再清空父目录）；
// 目标目录非空且不像本产品时弹确认框，说明会覆盖文件、卸载会整目录删除。
func TestWizardProtectsInstallParentDir(t *testing.T) {
	wizard := readPkgFile(t, "build/installer/windows/wizard.ps1")
	for _, want := range []string{
		"Join-ProductSubdir",
		"$txtPath.Text = Join-ProductSubdir $dlg.SelectedPath",
		"Test-ForeignDir",
		"if (Test-ForeignDir $dest)",
		"[System.Windows.Forms.MessageBox]::Show",
		"notEmpty",
	} {
		if !strings.Contains(wizard, want) {
			t.Errorf("wizard.ps1 缺少安装目录保护：%s", want)
		}
	}
}

// TestWindowsWizardBranding 锁住安装向导的品牌定制：
// 两个 Windows 安装器都挂同一套品牌位图（侧边图 + 页眉图，由应用图标用
// gen-wizard-bitmaps.ps1 生成）；桌面端向导保留产品化文案（欢迎 / 完成 /
// 卸载确认里明确告知数据清理范围）与「运行」勾选框。
func TestWindowsWizardBranding(t *testing.T) {
	for _, rel := range []string{
		"desktop/build/windows/nsis/project.nsi",
		"build/installer/windows/fast-https.nsi",
	} {
		nsi := readPkgFile(t, rel)
		for _, bmp := range []string{"wizard-side.bmp", "wizard-head.bmp"} {
			if !strings.Contains(nsi, bmp) {
				t.Errorf("%s 应引用向导品牌图 %s", rel, bmp)
			}
		}
		if !strings.Contains(nsi, "MUI_WELCOMEFINISHPAGE_BITMAP") || !strings.Contains(nsi, "MUI_HEADERIMAGE_BITMAP") {
			t.Errorf("%s 应设置 MUI_WELCOMEFINISHPAGE_BITMAP 与 MUI_HEADERIMAGE_BITMAP", rel)
		}
	}

	// 位图必须真实存在（缺图编译时才报错，太晚）
	for _, bmp := range []string{"wizard-side.bmp", "wizard-head.bmp"} {
		if _, err := os.Stat(filepath.Join("..", "..", "desktop", "build", "windows", "nsis", bmp)); err != nil {
			t.Errorf("向导品牌图缺失（用 desktop/build/windows/nsis/gen-wizard-bitmaps.ps1 生成）：%v", err)
		}
	}

	proj := readPkgFile(t, "desktop/build/windows/nsis/project.nsi")
	for _, want := range []string{
		`LangString MUI_TEXT_WELCOME_INFO_TITLE ${LANG_SIMPCHINESE}`,
		`LangString MUI_TEXT_WELCOME_INFO_TITLE ${LANG_ENGLISH}`,
		`LangString MUI_TEXT_FINISH_INFO_TEXT ${LANG_SIMPCHINESE}`,
		`LangString MUI_TEXT_FINISH_INFO_TEXT ${LANG_ENGLISH}`,
		`MUI_FINISHPAGE_RUN "$INSTDIR\${PRODUCT_EXECUTABLE}"`,
		`MUI_UNCONFIRMPAGE_TEXT_TOP "$(UNINST_CONFIRM_TOP)"`,
		`MUI_UNCONFIRMPAGE_TEXT_LOCATION "$(UNINST_CONFIRM_BODY)"`,
	} {
		if !strings.Contains(proj, want) {
			t.Errorf("桌面端安装向导缺少定制项：%s", want)
		}
	}
}

// TestWindowsInstallerIcons 锁住安装/卸载程序的图标：
// 两个 Windows 安装器都要用应用图标（setup.exe 与 uninstall.exe），
// 主安装器的「应用和功能」图标必须指向带图标的 uninstall.exe——
// fast-https.exe 没有内嵌图标资源，指向它只会显示系统默认图标。
func TestWindowsInstallerIcons(t *testing.T) {
	for _, rel := range []string{
		"desktop/build/windows/nsis/project.nsi",
		"build/installer/windows/fast-https.nsi",
	} {
		nsi := readPkgFile(t, rel)
		for _, want := range []string{"MUI_ICON", "MUI_UNICON", "icon.ico"} {
			if !strings.Contains(nsi, want) {
				t.Errorf("%s 应设置 %s（缺省会用 NSIS 默认图标）", rel, want)
			}
		}
	}

	server := readPkgFile(t, "build/installer/windows/fast-https.nsi")
	if !strings.Contains(server, `"DisplayIcon" "$INSTDIR\uninstall.exe"`) {
		t.Error(`fast-https.nsi 的 DisplayIcon 应指向 "$INSTDIR\uninstall.exe"`)
	}
	if strings.Contains(server, `"DisplayIcon" "$INSTDIR\${APP_EXE}"`) {
		t.Error("fast-https.nsi 的 DisplayIcon 不应指向没有图标的 fast-https.exe")
	}
}

// TestServerInstallerRegViewOnlyInsideBlocks 锁住 SetRegView 的位置：
// NSIS 只允许它出现在 Section / Function 内，写在顶层会直接编译失败
// （本次修复过程中就踩过一次）。逐行扫描，防止以后又挪到顶层。
func TestServerInstallerRegViewOnlyInsideBlocks(t *testing.T) {
	src := readPkgFile(t, "build/installer/windows/fast-https.nsi")
	inBlock := nsisInBlock(src)
	for i, line := range strings.Split(src, "\n") {
		code := strings.TrimSpace(line)
		if !strings.HasPrefix(code, "SetRegView") {
			continue
		}
		if !inBlock[i] {
			t.Errorf("第 %d 行 SetRegView 不在 Section/Function 内，makensis 会报错：%s", i+1, code)
		}
	}
}

// TestServerInstallerInstallDirMigration 锁住安装目录的跨视图兼容：
// 不再用 InstallDirRegKey（它固定读 32 位视图），改为先读 64 位、读不到
// 再回落旧的 32 位，最后切回 64 位，避免升级时丢自定义安装目录。
func TestServerInstallerInstallDirMigration(t *testing.T) {
	src := readPkgFile(t, "build/installer/windows/fast-https.nsi")
	if strings.Contains(src, "InstallDirRegKey") {
		t.Error("不应再用 InstallDirRegKey：它固定读 32 位视图，跨视图升级会丢安装目录")
	}

	onInit := nsisBlockBody(t, src, "Function .onInit", "FunctionEnd")
	read := `ReadRegStr $R0 HKLM "Software\${APP_NAME}" "InstallDir"`
	assertOrder(t, onInit, "onInit 的安装目录读取顺序",
		"SetRegView 64", read, "SetRegView 32", read, "SetRegView 64")
}

// TestServerInstallerCleansLegacyRegView 锁住旧 32 位条目的清理：
// 安装时先删旧视图，避免「应用和功能」同时出现两个 Fast-Https；
// 卸载时两个视图都删，免得旧版本残留清不掉。
func TestServerInstallerCleansLegacyRegView(t *testing.T) {
	src := readPkgFile(t, "build/installer/windows/fast-https.nsi")

	install := nsisBlockBody(t, src, `Section "Fast-Https 核心文件（必选）" SEC_CORE`, "SectionEnd")
	assertOrder(t, install, "安装段清理旧 32 位条目",
		"SetRegView 32",
		`DeleteRegKey HKLM "${UNINST_KEY}"`,
		`DeleteRegKey HKLM "Software\${APP_NAME}"`,
		"SetRegView 64",
	)
	if !strings.Contains(install, `WriteRegStr HKLM "${UNINST_KEY}" "DisplayName"`) {
		t.Error("安装段应在清理之后重新写入卸载项")
	}

	uninst := nsisBlockBody(t, src, `Section "Uninstall"`, "SectionEnd")
	for _, want := range []string{
		"SetRegView 64",
		"SetRegView 32",
		`DeleteRegKey HKLM "${UNINST_KEY}"`,
		`DeleteRegKey HKLM "Software\${APP_NAME}"`,
	} {
		if !strings.Contains(uninst, want) {
			t.Errorf("卸载段缺少清理项：%s", want)
		}
	}
}

// TestServerInstallerShortcutNaming 锁住用户可见的命名：
// 快捷方式统一叫 Fast-Https，卸载项名字不带版本号（版本由 DisplayVersion 提供）；
// 升级/卸载时旧的「Fast-Https 桌面管理端」「Fast-Https 安装目录」仍要清掉。
func TestServerInstallerShortcutNaming(t *testing.T) {
	src := readPkgFile(t, "build/installer/windows/fast-https.nsi")
	if !strings.Contains(src, `"DisplayName" "${APP_NAME}"`) {
		t.Error(`卸载项 DisplayName 应为 "${APP_NAME}"`)
	}
	if strings.Contains(src, `"DisplayName" "${APP_NAME} ${APP_VERSION}`) {
		t.Error("DisplayName 不应再拼版本号后缀")
	}

	install := nsisBlockBody(t, src, `Section "Fast-Https 核心文件（必选）" SEC_CORE`, "SectionEnd")
	if !strings.Contains(install, `CreateShortcut "$DESKTOP\Fast-Https.lnk"`) {
		t.Error(`桌面快捷方式应命名为 Fast-Https.lnk`)
	}
	if !strings.Contains(install, `CreateShortcut "$SMPROGRAMS\${APP_NAME}\Fast-Https.lnk"`) {
		t.Error(`开始菜单里的程序快捷方式应命名为 Fast-Https.lnk`)
	}
	if strings.Contains(install, `CreateShortcut "$DESKTOP\Fast-Https 桌面管理端.lnk"`) {
		t.Error("不应再创建旧命名的桌面快捷方式")
	}

	uninst := nsisBlockBody(t, src, `Section "Uninstall"`, "SectionEnd")
	for _, name := range []string{
		`Fast-Https.lnk`,
		`Fast-Https 桌面管理端.lnk`,
		`Fast-Https 安装目录.lnk`,
	} {
		if !strings.Contains(uninst, `Delete "$DESKTOP\`+name+`"`) {
			t.Errorf("卸载段应删除桌面快捷方式 %s", name)
		}
	}
}

// TestServerInstallerCompiles 用真实 makensis 编译一遍安装脚本。
// 结构性断言看不出的语法/上下文错误（如 SetRegView 放在顶层）只能靠编译发现；
// 未安装 NSIS 的机器跳过，不阻塞 Linux CI。
func TestServerInstallerCompiles(t *testing.T) {
	makensis, err := exec.LookPath("makensis")
	if err != nil {
		t.Skip("未安装 makensis，跳过 NSIS 编译校验")
	}
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	stage := t.TempDir()
	if err := os.WriteFile(filepath.Join(stage, "fast-https.exe"), []byte("dummy"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(stage, "config"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stage, "config", "fast-https.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "fast-https-setup.exe")

	cmd := exec.Command(makensis,
		"/DAPP_VERSION=1.7.1", "/DAPP_VERSION4=1.7.1.0", "/DAPP_ARCH=amd64",
		"/DSTAGE_DIR="+stage, "/DOUT_FILE="+out,
		"fast-https.nsi")
	cmd.Dir = filepath.Join(repoRoot, "build", "installer", "windows")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("makensis 编译失败: %v\n%s", err, output)
	}
	if _, err := os.Stat(out); err != nil {
		t.Fatalf("makensis 未生成安装包: %v", err)
	}
}

// nsisInBlock 标记每一行是否位于 Section / Function 内。
// SectionIn 之类的同类指令不会被误判成 Section 开头。
func nsisInBlock(src string) []bool {
	lines := strings.Split(src, "\n")
	in := make([]bool, len(lines))
	depth := false
	for i, line := range lines {
		lower := strings.ToLower(strings.TrimSpace(line))
		if strings.HasPrefix(lower, "section ") || lower == "section" || strings.HasPrefix(lower, "function ") {
			depth = true
		}
		in[i] = depth
		if strings.HasPrefix(lower, "sectionend") || strings.HasPrefix(lower, "functionend") {
			depth = false
		}
	}
	return in
}

// nsisBlockBody 取从 header 起、到第一个 endMarker 止的块内容。
func nsisBlockBody(t *testing.T, src, header, endMarker string) string {
	t.Helper()
	start := strings.Index(src, header)
	if start < 0 {
		t.Fatalf("找不到块起点：%s", header)
	}
	rest := src[start:]
	end := strings.Index(rest, endMarker)
	if end < 0 {
		t.Fatalf("块 %s 缺少结束标记 %s", header, endMarker)
	}
	return rest[:end]
}

// assertOrder 断言 parts 按给定顺序出现（同名片段可重复）。
func assertOrder(t *testing.T, src, what string, parts ...string) {
	t.Helper()
	pos := 0
	for _, part := range parts {
		idx := strings.Index(src[pos:], part)
		if idx < 0 {
			t.Fatalf("%s：缺少或顺序不对 %q", what, part)
		}
		pos += idx + len(part)
	}
}

// TestWindowsExeDefinesMatchInstalledNames 锁住占用检查目标与实际分发的
// 可执行名一致：宏定义改了名就会杀错进程，残留又回来了。
func TestWindowsExeDefinesMatchInstalledNames(t *testing.T) {
	for _, want := range []struct{ rel, def string }{
		{"desktop/build/windows/nsis/project.nsi", `!define SERVER_EXE "fast-https.exe"`},
		{"desktop/build/windows/nsis/project.nsi", `!define MONITOR_EXE "fast-https-monitor.exe"`},
		{"build/installer/windows/fast-https.nsi", `!define APP_EXE "fast-https.exe"`},
		{"build/installer/windows/fast-https.nsi", `!define DESKTOP_EXE "fast-https-desktop.exe"`},
		{"build/installer/windows/fast-https.nsi", `!define MONITOR_EXE "fast-https-monitor.exe"`},
	} {
		if nsi := readPkgFile(t, want.rel); !strings.Contains(nsi, want.def) {
			t.Errorf("%s 应包含 %s", want.rel, want.def)
		}
	}
	// 桌面端的 PRODUCT_EXECUTABLE 由 wails 工具宏定义为 <项目名>.exe
	if tools := readPkgFile(t, "desktop/build/windows/nsis/wails_tools.nsh"); !strings.Contains(tools, `!define PRODUCT_EXECUTABLE "${INFO_PROJECTNAME}.exe"`) {
		t.Error("wails_tools.nsh 的 PRODUCT_EXECUTABLE 应保持 ${INFO_PROJECTNAME}.exe（占用检查依赖它）")
	}
}

// TestTrayHasServiceActions 锁住托盘菜单的服务操作：托盘常驻是桌面的
// 第二入口，用户要求它支持基本的启停，缺了就是功能回退。
func TestTrayHasServiceActions(t *testing.T) {
	src := string(readPkgFileBytes(t, "desktop/tray.go"))
	for _, want := range []string{
		`menu.Add("启动服务")`,
		`menu.Add("停止服务")`,
		`menu.Add("重载配置")`,
	} {
		if !strings.Contains(src, want) {
			t.Errorf("tray.go 托盘菜单缺少服务操作：%s", want)
		}
	}
}

// TestServiceResultTextIsHumanReadable 服务操作的结果文案必须是中文人话，
// 不能把 CLI 的原始输出（zerolog JSON 行）直接回给界面。
//
// CLI 的 stop / start 会往 stdout 打 {"level":"info",...,"message":"..."}，
// 早期实现直接把这段文本当结果 toast 出来，用户看到的就是一串 JSON。
func TestServiceResultTextIsHumanReadable(t *testing.T) {
	src := string(readPkgFileBytes(t, "desktop/internal/view/state.go"))

	// StopServer 必须忽略 CLI 的原始 stdout，自己给出结果文案
	if strings.Contains(src, "text, err := cli.Run(dir, \"stop\")") {
		t.Error("StopServer 不应把 CLI 的原始输出当结果文案（会显示 zerolog JSON）")
	}
	for _, want := range []string{"服务已停止", "停止失败"} {
		if !strings.Contains(src, want) {
			t.Errorf("state.go 缺少服务停止的用户文案：%s", want)
		}
	}
}

// TestWindowsReloadSkipsHopelessAttempt Windows 上不存在可用的热重载，
// Service 层应直接走重启，而不是先跑一趟注定失败的 service reload。
func TestWindowsReloadSkipsHopelessAttempt(t *testing.T) {
	src := string(readPkgFileBytes(t, "desktop/service.go"))
	for _, want := range []string{
		"runtime.GOOS == \"windows\"",
		"view.RestartInstance(s.baseDir)",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("service.go 缺少 Windows 重载直连重启的分支：%s", want)
		}
	}
}

// readPkgFileBytes 与 readPkgFile 相同但返回原始字节，供非文本断言。
func readPkgFileBytes(t *testing.T, rel string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return data
}
