import AppKit
import Foundation

struct UpstreamInfo: Decodable {
    let mode: String
    let socks_addr: String?
    let http_addr: String?
    let usb_serial: String?
    let hotspot_ip: String?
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
    let local_socks_tcp: Int64
    let local_socks_udp: Int64
    let local_http: Int64
    let tun_enabled: Bool
    let tun_interface: String?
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

    private let vpnCtlPath = "/usr/local/libexec/phonetunnel/vpn-ctl"
    private let vpnCoreInstalledPath = "/usr/local/libexec/phonetunnel/phonetunnel-core"

    private var vpnCoreUpToDate: Bool {
        let fm = FileManager.default
        guard fm.fileExists(atPath: vpnCoreInstalledPath),
              let a = try? fm.attributesOfItem(atPath: vpnCoreInstalledPath),
              let b = try? fm.attributesOfItem(atPath: coreBinaryPath),
              let sizeA = a[.size] as? NSNumber,
              let sizeB = b[.size] as? NSNumber,
              sizeA == sizeB else {
            return false
        }
        let p = Process()
        p.executableURL = URL(fileURLWithPath: "/usr/bin/cmp")
        p.arguments = ["-s", vpnCoreInstalledPath, coreBinaryPath]
        try? p.run()
        p.waitUntilExit()
        return p.terminationStatus == 0
    }

    private var hasPasswordlessVpnHelper: Bool {
        guard FileManager.default.isExecutableFile(atPath: vpnCtlPath), vpnCoreUpToDate else { return false }
        let p = Process()
        p.executableURL = URL(fileURLWithPath: "/usr/bin/sudo")
        p.arguments = ["-n", vpnCtlPath, "status"]
        p.standardOutput = Pipe()
        p.standardError = Pipe()
        do {
            try p.run()
            p.waitUntilExit()
            return p.terminationStatus == 0
        } catch {
            return false
        }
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

    func applicationDidFinishLaunching(_ notification: Notification) {
        // Prevent duplicate instances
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

        // Check if already running (e.g. VPN LaunchDaemon or previous instance); if not, start Proxy mode immediately!
        fetchStatus { [weak self] payload in
            guard let self = self else { return }
            if let p = payload {
                self.updateUI(with: p)
                self.refreshPublicIP()
            } else {
                self.startProxyMode()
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
        stopLocalProxyProcess()
    }

    func windowShouldClose(_ sender: NSWindow) -> Bool {
        // Hide to Menu Bar instead of quitting so tunnel stays running continuously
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
        let rect = NSRect(x: 0, y: 0, width: 470, height: 420)
        window = NSWindow(
            contentRect: rect,
            styleMask: [.titled, .closable, .miniaturizable],
            backing: .buffered,
            defer: false
        )
        window.title = "PhoneTunnel — Mac ↔ Samsung İnternet Tüneli"
        window.delegate = self
        window.center()
        window.isReleasedWhenClosed = false
        window.appearance = NSAppearance(named: .darkAqua)
        window.backgroundColor = NSColor(calibratedRed: 0.06, green: 0.08, blue: 0.11, alpha: 1.0)

        let root = NSView(frame: rect)
        root.wantsLayer = true
        window.contentView = root

        let title = makeLabel("PhoneTunnel", size: 22, bold: true, color: .white)
        title.frame = NSRect(x: 24, y: 368, width: 300, height: 30)
        root.addSubview(title)

        let sub = makeLabel("USB & Hotspot Otomatik Geçişli İnternet Tüneli", size: 12, bold: false, color: NSColor(calibratedWhite: 0.65, alpha: 1))
        sub.frame = NSRect(x: 24, y: 348, width: 420, height: 18)
        root.addSubview(sub)

        badgeLabel = makeLabel("● BAŞLATILIYOR...", size: 13, bold: true, color: NSColor(calibratedRed: 0.0, green: 0.85, blue: 0.68, alpha: 1))
        badgeLabel.wantsLayer = true
        badgeLabel.layer?.cornerRadius = 8
        badgeLabel.layer?.backgroundColor = NSColor(calibratedRed: 0.06, green: 0.20, blue: 0.17, alpha: 1).cgColor
        badgeLabel.alignment = .center
        badgeLabel.frame = NSRect(x: 24, y: 306, width: 422, height: 30)
        root.addSubview(badgeLabel)

        // Info card
        let card = NSView(frame: NSRect(x: 24, y: 158, width: 422, height: 136))
        card.wantsLayer = true
        card.layer?.cornerRadius = 10
        card.layer?.backgroundColor = NSColor(calibratedRed: 0.09, green: 0.12, blue: 0.16, alpha: 1).cgColor
        root.addSubview(card)

        modeDetailLabel = makeLabel("Bağlantı Modu : Kontrol ediliyor...", size: 12, bold: false, color: .white, mono: true)
        modeDetailLabel.frame = NSRect(x: 14, y: 102, width: 394, height: 22)
        card.addSubview(modeDetailLabel)

        ipLabel = makeLabel("Çıkış IP      : Kontrol ediliyor...", size: 12, bold: true, color: NSColor(calibratedRed: 0.35, green: 0.78, blue: 1.0, alpha: 1), mono: true)
        ipLabel.frame = NSRect(x: 14, y: 78, width: 394, height: 22)
        card.addSubview(ipLabel)

        statsLabel = makeLabel("Trafik        : —\nArayüzler     : —", size: 11.5, bold: false, color: NSColor(calibratedWhite: 0.82, alpha: 1), mono: true)
        statsLabel.maximumNumberOfLines = 4
        statsLabel.frame = NSRect(x: 14, y: 10, width: 394, height: 64)
        card.addSubview(statsLabel)

        // Action buttons
        let vpnTitle = hasPasswordlessVpnHelper
            ? "Tam Sistem VPN Başlat (Tüm Uygulamalar — Tek Tık)"
            : "Tam Sistem VPN Başlat (İlk Sefer Yönetici İzni)"
        vpnButton = makeButton(vpnTitle, action: #selector(startVPNClicked))
        vpnButton.frame = NSRect(x: 24, y: 108, width: 422, height: 36)
        vpnButton.bezelColor = NSColor(calibratedRed: 0.0, green: 0.65, blue: 0.52, alpha: 1)
        root.addSubview(vpnButton)

        proxyButton = makeButton("Sistem Proxy Başlat (Şifresiz)", action: #selector(startProxyClicked))
        proxyButton.frame = NSRect(x: 24, y: 64, width: 205, height: 34)
        root.addSubview(proxyButton)

        stopButton = makeButton("Tüneli Durdur", action: #selector(stopClicked))
        stopButton.frame = NSRect(x: 241, y: 64, width: 205, height: 34)
        root.addSubview(stopButton)

        ipButton = makeButton("Çıkış IP Kontrol Et", action: #selector(checkIPClicked))
        ipButton.frame = NSRect(x: 24, y: 22, width: 205, height: 30)
        root.addSubview(ipButton)

        let wakeBtn = makeButton("Telefonu Uyandır (ADB)", action: #selector(wakeAndroidClicked))
        wakeBtn.frame = NSRect(x: 241, y: 22, width: 205, height: 30)
        root.addSubview(wakeBtn)

        logLabel = makeLabel("Pencereyi kapatsanız bile üst menü çubuğunda sürekli çalışır.", size: 10.5, bold: false, color: NSColor(calibratedWhite: 0.5, alpha: 1))
        logLabel.alignment = .center
        logLabel.frame = NSRect(x: 24, y: 4, width: 422, height: 14)
        root.addSubview(logLabel)
    }

    private func makeLabel(_ text: String, size: CGFloat, bold: Bool, color: NSColor, mono: Bool = false) -> NSTextField {
        let l = NSTextField(labelWithString: text)
        l.textColor = color
        if mono {
            l.font = NSFont.monospacedSystemFont(ofSize: size, weight: bold ? .semibold : .regular)
        } else {
            l.font = bold ? NSFont.boldSystemFont(ofSize: size) : NSFont.systemFont(ofSize: size)
        }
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
        // If root VPN is running, stop it first
        if lastKnownTun {
            stopRootVPN { [weak self] in
                self?.startProxyMode()
            }
        } else {
            startProxyMode()
        }
    }

    private func startProxyMode() {
        stopLocalProxyProcess()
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
            DispatchQueue.main.asyncAfter(deadline: .now() + 1.5) { [weak self] in
                self?.pollStatus()
                self?.refreshPublicIP()
            }
        } catch {
            setBadge("✗ BAŞLATILAMADI: \(error.localizedDescription)", active: false)
        }
    }

    @objc private func startVPNClicked() {
        stopLocalProxyProcess()
        runShell("/usr/bin/pkill", ["-TERM", "-f", "phonetunnel-core.*--system-proxy=true"])

        if hasPasswordlessVpnHelper {
            setBadge("● TAM SİSTEM VPN BAŞLATILIYOR...", active: false)
            DispatchQueue.global().async {
                self.runShell("/usr/bin/sudo", ["-n", self.vpnCtlPath, "start"])
                DispatchQueue.main.asyncAfter(deadline: .now() + 2.0) {
                    self.pollStatus()
                    self.refreshPublicIP()
                }
            }
            return
        }

        setBadge("● YÖNETİCİ İZNİ İSTENİYOR (YALNIZCA 1 KEZ)...", active: false)
        let user = NSUserName()
        let home = NSHomeDirectory()
        let cmd = "'\(helperInstallerPath)' '\(coreBinaryPath)' '\(user)' '\(home)' '\(adbPath)'"

        runAdminShellAsync(cmd) { [weak self] ok, errMsg in
            DispatchQueue.main.async {
                guard let self = self else { return }
                if !ok {
                    self.setBadge("○ VPN İPTAL EDİLDİ — SİSTEM PROXY'YE DÖNÜLÜYOR", active: false)
                    self.logLabel.stringValue = errMsg.isEmpty ? "Yönetici izni verilmedi." : errMsg
                    self.startProxyMode()
                    return
                }
                self.vpnButton.title = "Tam Sistem VPN Başlat (Tüm Uygulamalar — Tek Tık)"
                self.logLabel.stringValue = "Yönetici servisi kuruldu! Artık şifresiz ve Mac açılışında otomatik çalışır."
                DispatchQueue.main.asyncAfter(deadline: .now() + 2.5) {
                    self.pollStatus()
                    self.refreshPublicIP()
                }
            }
        }
    }

    @objc private func stopClicked() {
        stopLocalProxyProcess()
        if lastKnownTun || FileManager.default.fileExists(atPath: "/Library/LaunchDaemons/com.phonetunnel.vpn.plist") {
            stopRootVPN { [weak self] in
                self?.pollStatus()
            }
        } else {
            runShell("/usr/bin/pkill", ["-TERM", "-f", "phonetunnel-core"])
            DispatchQueue.main.asyncAfter(deadline: .now() + 0.6) { [weak self] in
                self?.pollStatus()
            }
        }
    }

    private func stopLocalProxyProcess() {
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
            DispatchQueue.global().async {
                self.runShell("/usr/bin/sudo", ["-n", self.vpnCtlPath, "stop"])
                DispatchQueue.main.asyncAfter(deadline: .now() + 0.8) {
                    completion()
                }
            }
            return
        }
        let cmd = "/bin/launchctl bootout system /Library/LaunchDaemons/com.phonetunnel.vpn.plist 2>/dev/null || true; /usr/bin/pkill -TERM -f 'phonetunnel-core' 2>/dev/null || true"
        runAdminShellAsync(cmd) { _, _ in
            DispatchQueue.main.asyncAfter(deadline: .now() + 0.8) {
                completion()
            }
        }
    }

    @objc private func checkIPClicked() {
        cachedPublicIP = "Kontrol ediliyor..."
        ipLabel.stringValue = "Çıkış IP      : Kontrol ediliyor..."
        refreshPublicIP()
    }

    @objc private func wakeAndroidClicked() {
        DispatchQueue.global().async {
            let token = (try? String(contentsOfFile: self.tokenPath, encoding: .utf8))?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
            self.runShell(self.adbPath, [
                "shell", "am", "start-foreground-service",
                "-n", "com.phonetunnel.app/.TunnelService",
                "-a", "com.phonetunnel.app.START",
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
        NSWorkspace.shared.open(URL(fileURLWithPath: logDir))
    }

    @objc private func quitApp() {
        stopLocalProxyProcess()
        NSApp.terminate(nil)
    }

    private func pollStatus() {
        fetchStatus { [weak self] payload in
            guard let self = self else { return }
            self.updateUI(with: payload)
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

        let scopeText = p.tun_enabled ? "TAM SİSTEM VPN (\(p.tun_interface ?? "utun"))" : "SİSTEM PROXY (1080/8080)"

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
            setBadge("◐ TELEFON BEKLENİYOR (USB veya Hotspot)", active: false)
            modeDetailLabel.stringValue = "Bağlantı Modu : Telefon aranıyor (USB / Hotspot)..."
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
            statsLabel.stringValue = "Trafik        : Telefon bağlantısı bekleniyor...\nArayüzler     : USB takın veya telefonun Hotspot'una bağlanın."
        }

        if modeChanged && (mode == "usb" || mode == "hotspot") {
            refreshPublicIP()
        }
    }

    private func refreshPublicIP() {
        guard !isCheckingIP else { return }
        isCheckingIP = true
        DispatchQueue.global().async {
            let proc = Process()
            proc.executableURL = URL(fileURLWithPath: "/usr/bin/curl")
            if self.lastKnownTun {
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
                self.cachedPublicIP = result
                self.ipLabel.stringValue = "Çıkış IP      : \(result)"
                self.menuIPItem.title = "Çıkış IP: \(result)"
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

    private func runShell(_ path: String, _ args: [String]) {
        let p = Process()
        p.executableURL = URL(fileURLWithPath: path)
        p.arguments = args
        p.standardOutput = Pipe()
        p.standardError = Pipe()
        try? p.run()
        p.waitUntilExit()
    }

    private func runAdminShellAsync(_ script: String, completion: @escaping (Bool, String) -> Void) {
        DispatchQueue.global().async {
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
