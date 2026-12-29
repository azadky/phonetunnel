import AppKit
import Foundation

struct UpstreamInfo: Decodable {
    let mode: String
    let socks_addr: String?
    let http_addr: String?
    let usb_serial: String?
    let hotspot_ip: String?
}

struct DiagnosticPayload: Decodable {
    let last_usb_err: String?
    let last_hotspot_ip: String?
    let last_hotspot_err: String?
    let summary: String?
}

struct PhoneHealthInfo: Decodable {
    let status: String
    let active_tcp: Int
    let active_udp: Int
    let total_conns: Int64
    let bytes_tx: Int64
    let bytes_rx: Int64
    let uptime_sec: Int64
    let ips: [String]?
}

struct TunnelStatusPayload: Decodable {
    let status: String
    let upstream: UpstreamInfo
    let phone_health: PhoneHealthInfo?
    let diagnostic: DiagnosticPayload?
    let local_socks_tcp: Int64
    let local_socks_udp: Int64
    let local_http: Int64
    let tun_enabled: Bool
    let tun_interface: String?
    let routes_attached: Bool?
}

final class AppDelegate: NSObject, NSApplicationDelegate, NSWindowDelegate {
    private var statusItem: NSStatusItem!
    private var window: NSWindow!

    private var badgeLabel: NSTextField!
    private var modeDetailLabel: NSTextField!
    private var ipLabel: NSTextField!
    private var statsLabel: NSTextField!
    private var logLabel: NSTextField!

    private var vpnButton: NSButton!
    private var proxyButton: NSButton!
    private var stopButton: NSButton!
    private var ipButton: NSButton!

    private var menuStatusItem: NSMenuItem!
    private var menuIPItem: NSMenuItem!
    private var menuLoginItem: NSMenuItem!

    private var proxyProcess: Process?
    private var pollTimer: Timer?
    private var lastKnownMode: String = ""
    private var lastKnownTun: Bool = false
    private var cachedPublicIP: String = "Kontrol ediliyor..."
    private var isCheckingIP = false
    private var isTransitioning = false
    private var helperReady = false

    private let vpnCtlPath = "/usr/local/libexec/phonetunnel/vpn-ctl"
    private let vpnCoreInstalledPath = "/usr/local/libexec/phonetunnel/phonetunnel-core"

    private let directSession: URLSession = {
        let cfg = URLSessionConfiguration.ephemeral
        cfg.connectionProxyDictionary = [:]
        cfg.timeoutIntervalForRequest = 2.0
        cfg.timeoutIntervalForResource = 3.0
        return URLSession(configuration: cfg)
    }()

    private var coreBinaryPath: String {
        if let res = Bundle.main.resourcePath {
            let bundled = (res as NSString).appendingPathComponent("phonetunnel-core")
            if FileManager.default.isExecutableFile(atPath: bundled) {
                return bundled
            }
        }
        return "/usr/local/libexec/phonetunnel/phonetunnel-core"
    }

    private var helperInstallerPath: String {
        if let res = Bundle.main.resourcePath {
            let bundled = (res as NSString).appendingPathComponent("install-vpn-helper.sh")
            if FileManager.default.isExecutableFile(atPath: bundled) {
                return bundled
            }
        }
        let bundleParent = (Bundle.main.bundlePath as NSString).deletingLastPathComponent
        return ((bundleParent as NSString).deletingLastPathComponent as NSString)
            .appendingPathComponent("scripts/install-vpn-helper.sh")
    }

    private var adbPath: String {
        let candidates = [
            "\(NSHomeDirectory())/Library/Android/sdk/platform-tools/adb",
            "/opt/homebrew/bin/adb",
            "/usr/local/bin/adb",
        ]
        for c in candidates where FileManager.default.isExecutableFile(atPath: c) {
            return c
        }
        return "adb"
    }

    private var tokenPath: String {
        "\(NSHomeDirectory())/.config/phonetunnel/token"
    }

    private var logDir: String {
        let dir = "\(NSHomeDirectory())/Library/Logs/phonetunnel"
        try? FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
        return dir
    }

    private var loginAgentPlistPath: String {
        "\(NSHomeDirectory())/Library/LaunchAgents/com.phonetunnel.app.plist"
    }

    private func checkVpnHelperAsync(completion: @escaping (Bool) -> Void) {
        DispatchQueue.global(qos: .utility).async {
            let fm = FileManager.default
            guard fm.isExecutableFile(atPath: self.vpnCtlPath),
                  fm.fileExists(atPath: self.vpnCoreInstalledPath) else {
                DispatchQueue.main.async {
                    self.helperReady = false
                    completion(false)
                }
                return
            }
            let cmp = Process()
            cmp.executableURL = URL(fileURLWithPath: "/usr/bin/cmp")
            cmp.arguments = ["-s", self.vpnCoreInstalledPath, self.coreBinaryPath]
            try? cmp.run()
            cmp.waitUntilExit()
            guard cmp.terminationStatus == 0 else {
                DispatchQueue.main.async {
                    self.helperReady = false
                    completion(false)
                }
                return
            }
            let p = Process()
            p.executableURL = URL(fileURLWithPath: "/usr/bin/sudo")
            p.arguments = ["-n", self.vpnCtlPath, "status"]
            p.standardOutput = Pipe()
            p.standardError = Pipe()
            var ok = false
            do {
                try p.run()
                p.waitUntilExit()
                ok = (p.terminationStatus == 0)
            } catch {}
            DispatchQueue.main.async {
                self.helperReady = ok
                completion(ok)
            }
        }
    }

    private func isVpnDaemonInstalled() -> Bool {
        FileManager.default.fileExists(atPath: "/Library/LaunchDaemons/com.phonetunnel.vpn.plist")
    }

    func applicationDidFinishLaunching(_ notification: Notification) {
        if let bundleId = Bundle.main.bundleIdentifier {
            let running = NSRunningApplication.runningApplications(withBundleIdentifier: bundleId)
            if running.count > 1 {
                for app in running where app.processIdentifier != ProcessInfo.processInfo.processIdentifier {
                    app.activate()
                }
                NSApp.terminate(nil)
                return
            }
        }

        setupMenuBar()
        setupWindow()
        showWindow()

        checkVpnHelperAsync { [weak self] ready in
            self?.vpnButton.title = ready
                ? "Tam Sistem VPN Başlat (Tüm Uygulamalar — Tek Tık)"
                : "Tam Sistem VPN Başlat (İlk Sefer / Güncelleme İzni)"
        }

        // Probe status (with brief retry so we never steal ports from LaunchDaemon starting at login!)
        fetchStatusWithRetry(attempts: 3) { [weak self] payload in
            guard let self = self else { return }
            if let p = payload {
                self.updateUI(with: p)
                if p.upstream.mode != "none" {
                    self.refreshPublicIP(useDirect: p.tun_enabled)
                }
            } else if !self.isVpnDaemonInstalled() {
                self.startProxyMode()
            } else {
                self.updateUI(with: nil)
            }
        }

        pollTimer = Timer.scheduledTimer(withTimeInterval: 2.0, repeats: true) { [weak self] _ in
            self?.pollStatus()
        }
    }

    func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows flag: Bool) -> Bool {
        showWindow()
        return true
    }

    func applicationWillTerminate(_ notification: Notification) {
        pollTimer?.invalidate()
        stopLocalProxyProcessSync()
    }

    func windowShouldClose(_ sender: NSWindow) -> Bool {
        window.orderOut(nil)
        return false
    }

    private func setupMenuBar() {
        statusItem = NSStatusBar.system.statusItem(withLength: NSStatusItem.variableLength)
        if let btn = statusItem.button {
            btn.title = "● PT"
            btn.font = NSFont.monospacedSystemFont(ofSize: 12, weight: .semibold)
        }

        let menu = NSMenu()
        menuStatusItem = NSMenuItem(title: "Durum: Başlatılıyor...", action: nil, keyEquivalent: "")
        menuStatusItem.isEnabled = false
        menu.addItem(menuStatusItem)

        menuIPItem = NSMenuItem(title: "Çıkış IP: —", action: nil, keyEquivalent: "")
        menuIPItem.isEnabled = false
        menu.addItem(menuIPItem)

        menu.addItem(NSMenuItem.separator())
        menu.addItem(makeMenuItem("Kontrol Penceresini Aç", action: #selector(showWindow)))
        menu.addItem(makeMenuItem("Tam Sistem VPN Başlat (Tüm Uygulamalar)", action: #selector(startVPNClicked)))
        menu.addItem(makeMenuItem("Sistem Proxy Başlat (Şifresiz)", action: #selector(startProxyClicked)))
        menu.addItem(makeMenuItem("Tüneli Durdur", action: #selector(stopClicked)))
        menu.addItem(NSMenuItem.separator())
        menu.addItem(makeMenuItem("Çıkış IP'sini Kontrol Et", action: #selector(checkIPClicked)))
        menu.addItem(makeMenuItem("Telefondaki Uygulamayı Uyandır (ADB)", action: #selector(wakeAndroidClicked)))
        menuLoginItem = makeMenuItem("Mac Açılışında Otomatik Başlat", action: #selector(toggleLoginAutoStart))
        menuLoginItem.state = FileManager.default.fileExists(atPath: loginAgentPlistPath) ? .on : .off
        menu.addItem(menuLoginItem)
        menu.addItem(makeMenuItem("Log Klasörünü Aç", action: #selector(openLogsClicked)))
        menu.addItem(NSMenuItem.separator())
        menu.addItem(makeMenuItem("Tüneli Kapat ve Çık", action: #selector(quitApp)))

        statusItem.menu = menu
    }

    private func makeMenuItem(_ title: String, action: Selector) -> NSMenuItem {
        let item = NSMenuItem(title: title, action: action, keyEquivalent: "")
        item.target = self
        return item
    }

    private func setupWindow() {
        let rect = NSRect(x: 0, y: 0, width: 490, height: 435)
        window = NSWindow(
            contentRect: rect,
            styleMask: [.titled, .closable, .miniaturizable],
            backing: .buffered,
            defer: false
        )
        window.title = "PhoneTunnel v1.2 — Mac ↔ Samsung İnternet Tüneli"
        window.delegate = self
        window.center()
        window.isReleasedWhenClosed = false
        window.appearance = NSAppearance(named: .darkAqua)
        window.backgroundColor = NSColor(calibratedRed: 0.06, green: 0.08, blue: 0.11, alpha: 1.0)

        let root = NSView(frame: rect)
        root.wantsLayer = true
        window.contentView = root

        let title = makeLabel("PhoneTunnel", size: 22, bold: true, color: .white)
        title.frame = NSRect(x: 24, y: 383, width: 300, height: 30)
        root.addSubview(title)

        let sub = makeLabel("USB & Hotspot Otomatik Geçişli İnternet Tüneli", size: 12, bold: false, color: NSColor(calibratedWhite: 0.65, alpha: 1))
        sub.frame = NSRect(x: 24, y: 363, width: 440, height: 18)
        root.addSubview(sub)

        badgeLabel = makeLabel("● BAŞLATILIYOR...", size: 12.5, bold: true, color: NSColor(calibratedRed: 0.0, green: 0.85, blue: 0.68, alpha: 1))
        badgeLabel.wantsLayer = true
        badgeLabel.layer?.cornerRadius = 8
        badgeLabel.layer?.backgroundColor = NSColor(calibratedRed: 0.06, green: 0.20, blue: 0.17, alpha: 1).cgColor
        badgeLabel.alignment = .center
        badgeLabel.frame = NSRect(x: 24, y: 320, width: 442, height: 30)
        root.addSubview(badgeLabel)

        let card = NSView(frame: NSRect(x: 24, y: 162, width: 442, height: 146))
        card.wantsLayer = true
        card.layer?.cornerRadius = 10
        card.layer?.backgroundColor = NSColor(calibratedRed: 0.09, green: 0.12, blue: 0.16, alpha: 1).cgColor
        root.addSubview(card)

        modeDetailLabel = makeLabel("Bağlantı Modu : Kontrol ediliyor...", size: 12, bold: false, color: .white, mono: true)
        modeDetailLabel.frame = NSRect(x: 14, y: 112, width: 414, height: 22)
        card.addSubview(modeDetailLabel)

        ipLabel = makeLabel("Çıkış IP      : Kontrol ediliyor...", size: 12, bold: true, color: NSColor(calibratedRed: 0.35, green: 0.78, blue: 1.0, alpha: 1), mono: true)
        ipLabel.frame = NSRect(x: 14, y: 88, width: 414, height: 22)
        card.addSubview(ipLabel)

        statsLabel = makeLabel("Trafik        : —\nArayüzler     : —", size: 11.5, bold: false, color: NSColor(calibratedWhite: 0.82, alpha: 1), mono: true)
        statsLabel.maximumNumberOfLines = 5
        statsLabel.frame = NSRect(x: 14, y: 8, width: 414, height: 76)
        card.addSubview(statsLabel)

        vpnButton = makeButton("Tam Sistem VPN Başlat (Tüm Uygulamalar)", action: #selector(startVPNClicked))
        vpnButton.frame = NSRect(x: 24, y: 112, width: 442, height: 36)
        vpnButton.bezelColor = NSColor(calibratedRed: 0.0, green: 0.65, blue: 0.52, alpha: 1)
        root.addSubview(vpnButton)

        proxyButton = makeButton("Sistem Proxy Başlat (Şifresiz)", action: #selector(startProxyClicked))
        proxyButton.frame = NSRect(x: 24, y: 68, width: 215, height: 34)
        root.addSubview(proxyButton)

        stopButton = makeButton("Tüneli Durdur", action: #selector(stopClicked))
        stopButton.frame = NSRect(x: 251, y: 68, width: 215, height: 34)
        root.addSubview(stopButton)

        ipButton = makeButton("Çıkış IP Kontrol Et", action: #selector(checkIPClicked))
        ipButton.frame = NSRect(x: 24, y: 26, width: 215, height: 30)
        root.addSubview(ipButton)

        let wakeBtn = makeButton("Telefonu Uyandır (ADB)", action: #selector(wakeAndroidClicked))
        wakeBtn.frame = NSRect(x: 251, y: 26, width: 215, height: 30)
        root.addSubview(wakeBtn)

        logLabel = makeLabel("Pencereyi kapatsanız bile üst menü çubuğunda sürekli çalışır.", size: 10.5, bold: false, color: NSColor(calibratedWhite: 0.55, alpha: 1))
        logLabel.alignment = .center
        logLabel.frame = NSRect(x: 24, y: 6, width: 442, height: 14)
        root.addSubview(logLabel)
    }

    private func setTransitioning(_ busy: Bool) {
        isTransitioning = busy
        vpnButton.isEnabled = !busy
        proxyButton.isEnabled = !busy
        stopButton.isEnabled = !busy
    }

    private func makeLabel(_ text: String, size: CGFloat, bold: Bool, color: NSColor, mono: Bool = false) -> NSTextField {
        let l = NSTextField(labelWithString: text)
        l.textColor = color
        l.font = mono
            ? NSFont.monospacedSystemFont(ofSize: size, weight: bold ? .semibold : .regular)
            : (bold ? NSFont.boldSystemFont(ofSize: size) : NSFont.systemFont(ofSize: size))
        return l
    }

    private func makeButton(_ title: String, action: Selector) -> NSButton {
        let b = NSButton(title: title, target: self, action: action)
        b.bezelStyle = .rounded
        return b
    }

    @objc private func showWindow() {
        NSApp.activate(ignoringOtherApps: true)
        window.makeKeyAndOrderFront(nil)
    }

    @objc private func startProxyClicked() {
        guard !isTransitioning else { return }
        setTransitioning(true)
        if lastKnownTun {
            stopRootVPN { [weak self] in
                self?.startProxyMode()
                self?.setTransitioning(false)
            }
        } else {
            startProxyMode()
            setTransitioning(false)
        }
    }

    private func startProxyMode() {
        stopLocalProxyProcessSync()
        setBadge("● SİSTEM PROXY BAŞLATILIYOR...", active: false)

        let proc = Process()
        proc.executableURL = URL(fileURLWithPath: coreBinaryPath)
        proc.arguments = [
            "--mode", "auto",
            "--system-proxy=true",
            "--token-file", tokenPath,
            "--adb", adbPath,
        ]
        let logFile = "\(logDir)/proxy.log"
        FileManager.default.createFile(atPath: logFile, contents: nil)
        if let fh = FileHandle(forWritingAtPath: logFile) {
            fh.seekToEndOfFile()
            proc.standardOutput = fh
            proc.standardError = fh
        }

        do {
            try proc.run()
            proxyProcess = proc
            DispatchQueue.main.asyncAfter(deadline: .now() + 1.2) { [weak self] in
                self?.pollStatus()
            }
        } catch {
            setBadge("✗ BAŞLATILAMADI: \(error.localizedDescription)", active: false)
        }
    }

    @objc private func startVPNClicked() {
        guard !isTransitioning else { return }
        setTransitioning(true)
        setBadge("● TAM SİSTEM VPN BAŞLATILIYOR...", active: false)

        DispatchQueue.global(qos: .userInitiated).async {
            self.stopLocalProxyProcessSync()
            self.runShell("/usr/bin/pkill", ["-TERM", "-f", "phonetunnel-core.*--system-proxy=true"])

            self.checkVpnHelperAsync { [weak self] ready in
                guard let self = self else { return }
                if ready {
                    DispatchQueue.global(qos: .userInitiated).async {
                        let status = self.runShellStatus("/usr/bin/sudo", ["-n", self.vpnCtlPath, "start"])
                        DispatchQueue.main.asyncAfter(deadline: .now() + 1.5) {
                            self.setTransitioning(false)
                            if status != 0 {
                                self.logLabel.stringValue = "VPN yardımcısı başlatılamadı (kod: \(status))."
                            }
                            self.pollStatus()
                        }
                    }
                    return
                }

                self.setBadge("● YÖNETİCİ İZNİ İSTENİYOR (YALNIZCA 1 KEZ)...", active: false)
                let user = NSUserName()
                let home = NSHomeDirectory()
                let cmd = "\(self.shellQuote(self.helperInstallerPath)) \(self.shellQuote(self.coreBinaryPath)) \(self.shellQuote(user)) \(self.shellQuote(home)) \(self.shellQuote(self.adbPath))"

                self.runAdminShellAsync(cmd) { ok, errMsg in
                    DispatchQueue.main.async {
                        self.setTransitioning(false)
                        if !ok {
                            self.setBadge("○ VPN İPTAL EDİLDİ", active: false)
                            self.logLabel.stringValue = errMsg.isEmpty ? "Yönetici izni verilmedi." : errMsg
                            self.pollStatus()
                            return
                        }
                        self.helperReady = true
                        self.vpnButton.title = "Tam Sistem VPN Başlat (Tüm Uygulamalar — Tek Tık)"
                        self.logLabel.stringValue = "VPN servisi kuruldu! Artık şifresiz ve tek tıkla çalışır."
                        DispatchQueue.main.asyncAfter(deadline: .now() + 1.5) {
                            self.pollStatus()
                        }
                    }
                }
            }
        }
    }

    @objc private func stopClicked() {
        guard !isTransitioning else { return }
        setTransitioning(true)
        setBadge("○ TÜNEL DURDURULUYOR...", active: false)
        DispatchQueue.global(qos: .userInitiated).async {
            self.stopLocalProxyProcessSync()
            if self.lastKnownTun || self.isVpnDaemonInstalled() {
                self.stopRootVPN { [weak self] in
                    self?.setTransitioning(false)
                    self?.pollStatus()
                }
            } else {
                self.runShell("/usr/bin/pkill", ["-TERM", "-f", "phonetunnel-core"])
                DispatchQueue.main.asyncAfter(deadline: .now() + 0.6) { [weak self] in
                    self?.setTransitioning(false)
                    self?.pollStatus()
                }
            }
        }
    }

    private func stopLocalProxyProcessSync() {
        if let proc = proxyProcess, proc.isRunning {
            proc.terminate()
            let deadline = Date().addingTimeInterval(2.0)
            while proc.isRunning && Date() < deadline {
                Thread.sleep(forTimeInterval: 0.05)
            }
        }
        proxyProcess = nil
    }

    private func stopRootVPN(completion: @escaping () -> Void) {
        if FileManager.default.isExecutableFile(atPath: vpnCtlPath) {
            DispatchQueue.global(qos: .userInitiated).async {
                let st = self.runShellStatus("/usr/bin/sudo", ["-n", self.vpnCtlPath, "stop"])
                if st == 0 {
                    DispatchQueue.main.asyncAfter(deadline: .now() + 0.4) { completion() }
                    return
                }
                let cmd = "/bin/launchctl disable system/com.phonetunnel.vpn 2>/dev/null || true; /bin/launchctl bootout system /Library/LaunchDaemons/com.phonetunnel.vpn.plist 2>/dev/null || true"
                self.runAdminShellAsync(cmd) { _, _ in
                    DispatchQueue.main.asyncAfter(deadline: .now() + 0.6) { completion() }
                }
            }
            return
        }
        let cmd = "/bin/launchctl disable system/com.phonetunnel.vpn 2>/dev/null || true; /bin/launchctl bootout system /Library/LaunchDaemons/com.phonetunnel.vpn.plist 2>/dev/null || true"
        runAdminShellAsync(cmd) { _, _ in
            DispatchQueue.main.asyncAfter(deadline: .now() + 0.6) { completion() }
        }
    }

    @objc private func checkIPClicked() {
        cachedPublicIP = "Kontrol ediliyor..."
        ipLabel.stringValue = "Çıkış IP      : Kontrol ediliyor..."
        refreshPublicIP(useDirect: lastKnownTun)
    }

    @objc private func wakeAndroidClicked() {
        DispatchQueue.global(qos: .userInitiated).async {
            let token = (try? String(contentsOfFile: self.tokenPath, encoding: .utf8))?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
            self.runShell(self.adbPath, [
                "shell", "am", "broadcast", "--user", "0",
                "-n", "com.phonetunnel.app/.AdbControlReceiver",
                "-a", "com.phonetunnel.app.ADB_START",
                "--es", "token", token,
            ])
            DispatchQueue.main.asyncAfter(deadline: .now() + 1.0) {
                self.pollStatus()
            }
        }
    }

    @objc private func toggleLoginAutoStart() {
        let fm = FileManager.default
        if fm.fileExists(atPath: loginAgentPlistPath) {
            runShell("/bin/launchctl", ["bootout", "gui/\(getuid())", loginAgentPlistPath])
            try? fm.removeItem(atPath: loginAgentPlistPath)
            menuLoginItem.state = .off
            logLabel.stringValue = "Açılışta otomatik başlatma kapatıldı."
        } else {
            let appPath = Bundle.main.bundlePath
            let plist = """
            <?xml version="1.0" encoding="UTF-8"?>
            <!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
            <plist version="1.0">
            <dict>
                <key>Label</key>
                <string>com.phonetunnel.app</string>
                <key>ProgramArguments</key>
                <array>
                    <string>/usr/bin/open</string>
                    <string>-g</string>
                    <string>\(appPath)</string>
                </array>
                <key>RunAtLoad</key>
                <true/>
            </dict>
            </plist>
            """
            let agentsDir = (loginAgentPlistPath as NSString).deletingLastPathComponent
            try? fm.createDirectory(atPath: agentsDir, withIntermediateDirectories: true)
            try? plist.write(toFile: loginAgentPlistPath, atomically: true, encoding: .utf8)
            menuLoginItem.state = .on
            logLabel.stringValue = "Mac açılışında otomatik başlatma açıldı."
        }
    }

    @objc private func openLogsClicked() {
        NSWorkspace.shared.open(URL(fileURLWithPath: "/var/log/phonetunnel"))
    }

    @objc private func quitApp() {
        pollTimer?.invalidate()
        stopLocalProxyProcessSync()
        if lastKnownTun {
            stopRootVPN {
                NSApp.terminate(nil)
            }
        } else {
            NSApp.terminate(nil)
        }
    }

    private func pollStatus() {
        fetchStatus { [weak self] payload in
            self?.updateUI(with: payload)
        }
    }

    private func fetchStatusWithRetry(attempts: Int, completion: @escaping (TunnelStatusPayload?) -> Void) {
        fetchStatus { [weak self] payload in
            if payload != nil || attempts <= 1 {
                completion(payload)
            } else {
                DispatchQueue.main.asyncAfter(deadline: .now() + 0.7) {
                    self?.fetchStatusWithRetry(attempts: attempts - 1, completion: completion)
                }
            }
        }
    }

    private func fetchStatus(completion: @escaping (TunnelStatusPayload?) -> Void) {
        guard let url = URL(string: "http://127.0.0.1:8080/status") else {
            completion(nil)
            return
        }
        directSession.dataTask(with: url) { data, resp, err in
            guard err == nil,
                  let http = resp as? HTTPURLResponse, http.statusCode == 200,
                  let data = data,
                  let decoded = try? JSONDecoder().decode(TunnelStatusPayload.self, from: data)
            else {
                DispatchQueue.main.async { completion(nil) }
                return
            }
            DispatchQueue.main.async { completion(decoded) }
        }.resume()
    }

    private func updateUI(with payload: TunnelStatusPayload?) {
        guard let p = payload else {
            lastKnownTun = false
            lastKnownMode = ""
            cachedPublicIP = "—"
            setBadge("○ DURDURULDU — TÜNEL KAPALI", active: false)
            modeDetailLabel.stringValue = "Bağlantı Modu : Kapalı"
            ipLabel.stringValue = "Çıkış IP      : —"
            statsLabel.stringValue = "Trafik        : —\nArayüzler     : Başlatmak için aşağıdaki butonları kullanın."
            statusItem.button?.title = "○ PT"
            menuStatusItem.title = "Durum: Kapalı"
            menuIPItem.title = "Çıkış IP: —"
            return
        }

        let mode = p.upstream.mode
        let modeChanged = (mode != lastKnownMode || p.tun_enabled != lastKnownTun)
        lastKnownMode = mode
        lastKnownTun = p.tun_enabled

        let routesOn = p.routes_attached ?? p.tun_enabled
        let scopeText: String
        if p.tun_enabled {
            scopeText = routesOn
                ? "TAM SİSTEM VPN (\(p.tun_interface ?? "utun"))"
                : "VPN HAZIR (Normal Wi-Fi serbest)"
        } else {
            scopeText = "SİSTEM PROXY (1080/8080)"
        }

        if mode == "usb" {
            let serial = p.upstream.usb_serial ?? "Android"
            setBadge("● AKTİF — USB (\(serial)) • \(scopeText)", active: true)
            modeDetailLabel.stringValue = "Bağlantı Modu : USB (ADB) → \(scopeText)"
            statusItem.button?.title = p.tun_enabled ? "● PT VPN" : "● PT USB"
            menuStatusItem.title = "Aktif: USB (\(serial)) [\(p.tun_enabled ? "VPN" : "Proxy")]"
        } else if mode == "hotspot" {
            let hip = p.upstream.hotspot_ip ?? "?"
            setBadge("● AKTİF — HOTSPOT (\(hip)) • \(scopeText)", active: true)
            modeDetailLabel.stringValue = "Bağlantı Modu : Hotspot (\(hip)) → \(scopeText)"
            statusItem.button?.title = p.tun_enabled ? "● PT VPN" : "● PT Wi-Fi"
            menuStatusItem.title = "Aktif: Hotspot (\(hip)) [\(p.tun_enabled ? "VPN" : "Proxy")]"
        } else {
            cachedPublicIP = "—"
            setBadge("◐ TELEFON BEKLENİYOR (USB veya Hotspot)", active: false)
            let summary = p.diagnostic?.summary ?? "USB takın veya telefonun Hotspot'una bağlanın."
            modeDetailLabel.stringValue = "Durum         : \(summary)"
            statusItem.button?.title = "◐ PT"
            menuStatusItem.title = "Telefon bekleniyor..."
        }

        ipLabel.stringValue = "Çıkış IP      : \(cachedPublicIP)"
        menuIPItem.title = "Çıkış IP: \(cachedPublicIP)"

        if let h = p.phone_health {
            let ips = (h.ips ?? []).joined(separator: ", ")
            statsLabel.stringValue = String(
                format: "Trafik        : ↑ %@  ↓ %@  (TCP:%d UDP:%d)\nÇalışma       : %d sn  |  Toplam Bağlantı: %lld\nTelefon Ağları: %@",
                formatBytes(h.bytes_tx), formatBytes(h.bytes_rx),
                h.active_tcp, h.active_udp, h.uptime_sec, h.total_conns, ips
            )
        } else {
            let diagTxt = p.diagnostic?.summary ?? "Telefon bekleniyor (normal Wi-Fi engellenmez)."
            statsLabel.stringValue = "Bilgi         : \(diagTxt)\nİpucu         : Telefonda PhoneTunnel'ın açık olduğundan emin olun."
        }

        if modeChanged && (mode == "usb" || mode == "hotspot") {
            refreshPublicIP(useDirect: p.tun_enabled && routesOn)
        }
    }

    private func refreshPublicIP(useDirect: Bool) {
        guard !isCheckingIP else { return }
        isCheckingIP = true
        DispatchQueue.global(qos: .utility).async {
            let proc = Process()
            proc.executableURL = URL(fileURLWithPath: "/usr/bin/curl")
            if useDirect {
                proc.arguments = ["-sS", "--max-time", "6", "https://api.ipify.org"]
            } else {
                proc.arguments = ["-sS", "--max-time", "6", "--socks5-hostname", "127.0.0.1:1080", "https://api.ipify.org"]
            }
            let pipe = Pipe()
            proc.standardOutput = pipe
            proc.standardError = Pipe()
            var result = "Alınamadı"
            do {
                try proc.run()
                proc.waitUntilExit()
                let data = pipe.fileHandleForReading.readDataToEndOfFile()
                if let ip = String(data: data, encoding: .utf8)?.trimmingCharacters(in: .whitespacesAndNewlines), !ip.isEmpty {
                    result = ip
                }
            } catch {}
            DispatchQueue.main.async {
                self.isCheckingIP = false
                if self.lastKnownMode != "" && self.lastKnownMode != "none" {
                    self.cachedPublicIP = result
                    self.ipLabel.stringValue = "Çıkış IP      : \(result)"
                    self.menuIPItem.title = "Çıkış IP: \(result)"
                }
            }
        }
    }

    private func setBadge(_ text: String, active: Bool) {
        badgeLabel.stringValue = text
        if active {
            badgeLabel.textColor = NSColor(calibratedRed: 0.0, green: 0.90, blue: 0.72, alpha: 1)
            badgeLabel.layer?.backgroundColor = NSColor(calibratedRed: 0.05, green: 0.22, blue: 0.18, alpha: 1).cgColor
        } else {
            badgeLabel.textColor = NSColor(calibratedRed: 0.98, green: 0.65, blue: 0.25, alpha: 1)
            badgeLabel.layer?.backgroundColor = NSColor(calibratedRed: 0.22, green: 0.15, blue: 0.08, alpha: 1).cgColor
        }
    }

    private func formatBytes(_ bytes: Int64) -> String {
        let d = Double(bytes)
        if d < 1024 { return "\(bytes) B" }
        if d < 1024 * 1024 { return String(format: "%.1f KB", d / 1024) }
        if d < 1024 * 1024 * 1024 { return String(format: "%.2f MB", d / (1024 * 1024)) }
        return String(format: "%.2f GB", d / (1024 * 1024 * 1024))
    }

    private func shellQuote(_ s: String) -> String {
        "'" + s.replacingOccurrences(of: "'", with: "'\\''") + "'"
    }

    private func runShell(_ path: String, _ args: [String]) {
        _ = runShellStatus(path, args)
    }

    @discardableResult
    private func runShellStatus(_ path: String, _ args: [String]) -> Int32 {
        let p = Process()
        p.executableURL = URL(fileURLWithPath: path)
        p.arguments = args
        p.standardOutput = Pipe()
        p.standardError = Pipe()
        do {
            try p.run()
            p.waitUntilExit()
            return p.terminationStatus
        } catch {
            return -1
        }
    }

    private func runAdminShellAsync(_ script: String, completion: @escaping (Bool, String) -> Void) {
        DispatchQueue.global(qos: .userInitiated).async {
            let escaped = script
                .replacingOccurrences(of: "\\", with: "\\\\")
                .replacingOccurrences(of: "\"", with: "\\\"")
            let appleScript = "do shell script \"\(escaped)\" with administrator privileges"
            let p = Process()
            p.executableURL = URL(fileURLWithPath: "/usr/bin/osascript")
            p.arguments = ["-e", appleScript]
            let errPipe = Pipe()
            p.standardOutput = Pipe()
            p.standardError = errPipe
            do {
                try p.run()
                p.waitUntilExit()
                let errData = errPipe.fileHandleForReading.readDataToEndOfFile()
                let errStr = String(data: errData, encoding: .utf8)?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
                completion(p.terminationStatus == 0, errStr)
            } catch {
                completion(false, error.localizedDescription)
            }
        }
    }
}

let app = NSApplication.shared
app.setActivationPolicy(.regular)
let delegate = AppDelegate()
app.delegate = delegate
app.run()
