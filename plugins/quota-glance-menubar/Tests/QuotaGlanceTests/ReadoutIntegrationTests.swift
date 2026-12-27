import AppKit
import GlanceCore
import WebKit
import XCTest
@testable import QuotaGlance

final class ReadoutIntegrationTests: XCTestCase {
    @MainActor
    func testSettingsMenuOnlyMarksAChoiceUnavailableAfterASummary() throws {
        _ = NSApplication.shared
        let chosen = MenuBarReadout.defaultWindows
        var state = QuotaReadoutState()
        let logos = ProviderLogos(directory: nil)
        func menu() -> (NSMenu, NSMenuItem?) {
            let cell = state.cells(for: [chosen[0]])[0]
            return SettingsWindowController.windowMenu(for: cell, windows: state.windows, chosen: chosen, logos: logos)
        }
        let initial = try XCTUnwrap(menu().1?.attributedTitle?.string)
        XCTAssertEqual(initial, "S\tSession")
        let empty = Data(#"{"stale":true,"windows":[]}"#.utf8)
        state.receive(try JSONDecoder().decode(QuotaReadoutSnapshot.self, from: empty))
        XCTAssertEqual(menu().1?.attributedTitle?.string, "S\tSession (unavailable)")
        let weekly = Data("""
        {"stale":false,"windows":[
          {"selection":{"providerID":"claude","rowID":"weekly"},"title":"Claude · Weekly","remainingPercent":42}]}
        """.utf8)
        state.receive(try JSONDecoder().decode(QuotaReadoutSnapshot.self, from: weekly))
        let (options, current) = menu()
        XCTAssertEqual(current?.attributedTitle?.string, "S\tSession (unavailable)")
        let other = try XCTUnwrap(options.items.first { ($0.representedObject as? QuotaSelection) == chosen[1] })
        XCTAssertEqual(other.attributedTitle?.string, "W\tWeekly (in row 2)")
        XCTAssertFalse(other.isEnabled)
    }

    @MainActor
    func testBridgeKeepsTheDashboardProxyPrefixAndUsesRootForCustomPaths() throws {
        let root = "https://quota.example.com", alternate = root + ":8443"
        for (address, origin, path, prefix) in [
            ("https://QUOTA.example.com:443", root, "/proxy/v0/resource/plugins/quota-glance/app", "/proxy"),
            (root, root, "/edge/v0/team/v0/resource/plugins/quota-glance/app", "/edge/v0/team"),
            (alternate, alternate, "/a%20b/v0/resource/plugins/quota-glance/app", "/a%20b"),
            (root, root, "/edge/v0/custom/app", ""),
            (root, root, "", ""),
        ] {
            let location = try DashboardLocation(address + path)
            let source = try XCTUnwrap(QuotaReadoutController.script("__QUOTA_GLANCE_CONFIG__", for: location, session: "test"))
            let config = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(source.utf8)) as? [String: Any])
            XCTAssertEqual(config["origin"] as? String, origin)
            XCTAssertEqual(config["path"] as? String, path.isEmpty ? "/" : path)
            XCTAssertEqual(config["summaryPaths"] as? [String], ["management", "resource"].map {
                "\(prefix)/v0/\($0)/plugins/quota-glance/summary"
            }, path)
        }
    }

    @MainActor
    private func bridge(transport: String) throws -> (WKWebView, QuotaReadoutController, DashboardLocation) {
        _ = NSApplication.shared
        let directory = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let source = try String(contentsOf: directory.appendingPathComponent("Resources/QuotaReadout.js"))
        let location = try DashboardLocation("https://quota.example.com/proxy/v0/resource/plugins/quota-glance/app")
        let webView = WKWebView(frame: .zero, configuration: WKWebViewConfiguration())
        let readout = QuotaReadoutController(webView: webView)
        readout.configure(location, scriptSource: transport + "\n" + source)
        return (webView, readout, location)
    }

    @MainActor
    private func load(_ webView: WKWebView, at location: DashboardLocation) async {
        let ready = NavigationReady()
        webView.navigationDelegate = ready
        webView.loadHTMLString("<html><body>Dashboard fixture</body></html>", baseURL: location.url)
        await fulfillment(of: [ready.finished], timeout: 20)
        withExtendedLifetime(ready) {}
    }

    @MainActor
    func testIconOnlyCanAskForWindowsOnceAfterAnEmptySummary() async throws {
        let transport = """
        window.reads = 0;
        window.fetch = async () => new Response(JSON.stringify({schemaVersion:1,stale:false,
          providers: ++window.reads === 1 ? [] : [{
            id:'claude',title:'Claude',order:1,rows:[{rowId:'session',title:'Session',order:1,
            aggregate:{memberCount:1,remainingPercent:43}}]}]}));
        """
        let (webView, readout, location) = try bridge(transport: transport)
        defer { readout.onChange = nil; readout.stop() }
        let empty = XCTestExpectation(description: "The page reported an empty roster")
        readout.onChange = { if readout.state.hasSummary && readout.state.windows.isEmpty { empty.fulfill() } }
        await load(webView, at: location)
        _ = try await webView.callAsyncJavaScript("await fetch('/proxy/v0/resource/plugins/quota-glance/summary'); return true;",
                                                 arguments: [:], in: nil, contentWorld: .page)
        await fulfillment(of: [empty], timeout: 10)
        let populated = XCTestExpectation(description: "Settings loaded the newly available row")
        readout.onChange = { if readout.state.windows.count == 1 { populated.fulfill() } }
        readout.requestWindows()
        await fulfillment(of: [populated], timeout: 10)
        readout.requestWindows()
        readout.pageDidLoad()
        let reads = try await webView.evaluateJavaScript("window.reads")
        XCTAssertEqual(reads as? Int, 2)
        XCTAssertNil(readout.recovery.pending)
    }

    @MainActor
    func testIconOnlyCancelsAPendingRetryAndIgnoresALateNetworkFailure() async throws {
        let transport = """
        window.reads = 0;
        window.fetch = async () => {
          window.reads += 1;
          if (window.reads === 2) throw new TypeError('Load failed');
          if (window.reads === 3) return new Promise((_, reject) => {
            window.failPoll = () => reject(new TypeError('Load failed'));
            window.started();
          });
          return new Response(JSON.stringify({schemaVersion:1,stale:false,providers:[{
            id:'claude',title:'Claude',order:1,rows:[{rowId:'session',title:'Session',order:1,
            aggregate:{memberCount:1,remainingPercent:43}}]}]}));
        };
        """
        let (webView, readout, location) = try bridge(transport: transport)
        defer { readout.onChange = nil; readout.stop() }
        readout.setEnabled(true)
        let queued = XCTestExpectation(description: "The first failure queued a retry")
        readout.onChange = { if readout.recovery.pending == .poll { queued.fulfill() } }
        await load(webView, at: location)
        _ = try await webView.callAsyncJavaScript("""
          await fetch('/proxy/v0/resource/plugins/quota-glance/summary');
          await window.__quotaGlanceReadout.refresh();
          await new Promise(resolve => {
            window.started = resolve;
            window.poll = window.__quotaGlanceReadout.refresh();
          });
          return true;
          """, arguments: [:], in: nil, contentWorld: .page)
        await fulfillment(of: [queued], timeout: 10)
        XCTAssertFalse(readout.state.windows.isEmpty)
        readout.setEnabled(false)
        readout.restartRecovery()
        XCTAssertNil(readout.recovery.pending)

        let late = XCTestExpectation(description: "The in-flight poll failed after disabling the clock")
        readout.onChange = { late.fulfill() }
        _ = try await webView.callAsyncJavaScript("window.failPoll(); await window.poll; return true;",
                                                 arguments: [:], in: nil, contentWorld: .page)
        await fulfillment(of: [late], timeout: 10)
        XCTAssertNil(readout.recovery.pending)
        let retried = XCTestExpectation(description: "No readout work at the quick retry deadline")
        retried.isInverted = true
        readout.onChange = { retried.fulfill() }
        await fulfillment(of: [retried], timeout: 2.5)
        let reads = try await webView.evaluateJavaScript("window.reads")
        XCTAssertEqual(reads as? Int, 3)
        readout.pageDidFail(.network)
        readout.setEnabled(false)
        XCTAssertEqual(readout.recovery.pending, .page)
    }

    func testSelectionPersistsAndChangingDashboardResetsItsWindows() throws {
        let name = "QuotaGlanceTests.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: name)!
        defer { defaults.removePersistentDomain(forName: name) }
        let settings = AppSettings(defaults: defaults)
        let location = try DashboardLocation("https://quota.example.com/app")
        settings.save(location)
        let fable = QuotaSelection(providerID: "claude", rowID: "weekly_fable")
        let choice = MenuBarReadout(style: .splitPill, windows: [fable], badge: .off, showsAppIcon: true)
        settings.save(location, readout: choice)
        XCTAssertEqual(AppSettings(defaults: defaults).readout, choice)
        // A different dashboard resets the windows to the default pair and keeps the style.
        settings.save(try DashboardLocation("https://other.example.com/app"), readout: choice)
        XCTAssertEqual(settings.readout, MenuBarReadout(style: .splitPill, windows: MenuBarReadout.defaultWindows, badge: .off, showsAppIcon: true))
    }

    @MainActor
    func testNativePollFailureAndDeadlineCannotHideANewerDashboardReading() async throws {
        // Hold the native call while a page reading reaches Swift. The two
        // completions here occur outside the JavaScript bridge's ordering.
        let transport = """
        window.__quotaGlanceReadout = {refresh() {
          if (window.failPoll) throw new Error('New poll failed');
          return new Promise((resolve, reject) => {
            window.failPoll = () => reject(new Error('Old poll failed'));
            window.webkit.messageHandlers.quotaGlanceReadout.postMessage({
              session: (__QUOTA_GLANCE_CONFIG__).session, kind: 'snapshot',
              snapshot: {stale: false, windows: [{
                selection: {providerID: 'claude', rowID: 'session'}, title: 'Claude · Session', remainingPercent: 18
              }]}
            });
          });
        }};
        """
        for timeout in [false, true] {
            let (webView, readout, location) = try bridge(transport: transport)
            defer { readout.onChange = nil; readout.stop() }
            await load(webView, at: location)
            let received = XCTestExpectation(description: "Dashboard reported while the native call was pending")
            readout.onChange = {
                if readout.state.windows.first?.remainingPercent == 18 { received.fulfill() }
            }
            readout.refresh()
            await fulfillment(of: [received], timeout: 10)
            readout.onChange = nil
            XCTAssertTrue(readout.state.isCurrent())
            let deadline = try XCTUnwrap(readout.deadline)
            if timeout {
                deadline.fire()
            } else {
                _ = try await webView.evaluateJavaScript("window.failPoll(); true")
            }
            let end = ContinuousClock.now + .seconds(5)
            while readout.deadline != nil && ContinuousClock.now < end {
                try await Task.sleep(for: .milliseconds(10))
            }
            XCTAssertNil(readout.deadline)
            XCTAssertTrue(readout.state.isCurrent(), timeout ? "The deadline hid the reading" : "The failure hid the reading")
            if timeout { _ = try await webView.evaluateJavaScript("window.failPoll(); true") }

            let failed = XCTestExpectation(description: "A subsequent failure with no newer reading still counts")
            readout.onChange = { if !readout.state.isCurrent() { failed.fulfill() } }
            readout.refresh()
            await fulfillment(of: [failed], timeout: 10)
        }
    }

    @MainActor
    func testNativeRefreshExecutesBridgeInAWebViewWithoutAWindow() async throws {
        // A deterministic transport in a real WebKit page, with no visible
        // window and no page timer. The native call alone initiates the update.
        let transport = """
        window.testPercent = 43;
        window.fetch = async () => new Response(JSON.stringify({schemaVersion:1,stale:false,providers:[{
          id:'claude',title:'Claude',order:1,rows:[{rowId:'weekly_fable',title:'Weekly (Fable)',order:1,
          aggregate:{memberCount:1,remainingPercent:window.testPercent}}]}]}));
        """
        let (webView, readout, location) = try bridge(transport: transport)
        defer { readout.stop() }
        let updated = XCTestExpectation(description: "Hidden WebKit updated the native quota state")
        let selection = QuotaSelection(providerID: "claude", rowID: "weekly_fable")
        readout.onChange = {
            if readout.state.presentation(for: selection).text == "18%" { updated.fulfill() }
        }
        defer { readout.onChange = nil }
        await load(webView, at: location)
        XCTAssertNil(webView.window)
        _ = try await webView.callAsyncJavaScript("""
          await fetch('/proxy/v0/resource/plugins/quota-glance/summary');
          await window.__quotaGlanceReadout.refresh();
          window.testPercent = 18;
          return true;
          """, arguments: [:], in: nil, contentWorld: .page)
        readout.refresh()
        await fulfillment(of: [updated], timeout: 10)
    }

    // CPA counts a refused management key toward its ban, and a console read
    // that got no answer may have been counted: the native clock never repeats it.
    @MainActor
    func testConsoleReadWithoutAnAnswerIsNeverRepeated() async throws {
        // The server answers the reachability check (CPA 404s a HEAD for the
        // page), so the console read itself is what goes unanswered.
        let transport = """
        window.reads = 0;
        window.heads = 0;
        window.fetch = async (input, init) => {
          if ((init?.method ?? input?.method ?? 'GET') === 'HEAD') {
            window.heads += 1;
            return new Response(null, {status: 404});
          }
          window.reads += 1;
          if (window.offline) throw new TypeError('Load failed');
          return new Response(JSON.stringify({schemaVersion:1,stale:false,providers:[{
            id:'claude',title:'Claude',order:1,rows:[{rowId:'weekly_fable',title:'Weekly (Fable)',order:1,
            aggregate:{memberCount:1,remainingPercent:43}}]}]}));
        };
        """
        let (webView, readout, location) = try bridge(transport: transport)
        defer { readout.stop() }
        await load(webView, at: location)
        let reads = try await webView.callAsyncJavaScript("""
          await fetch('/proxy/v0/management/plugins/quota-glance/summary', {headers:{Authorization:'Bearer test-only'}});
          await window.__quotaGlanceReadout.refresh();
          window.offline = true;
          await window.__quotaGlanceReadout.refresh();
          window.offline = false;
          await window.__quotaGlanceReadout.refresh();
          await window.__quotaGlanceReadout.refresh();
          return [window.reads, window.heads];
          """, arguments: [:], in: nil, contentWorld: .page)
        XCTAssertEqual(reads as? [Int], [3, 2],
                       "The page's read, a replay, and the replay with no answer, each replay checked first; nothing after it")
    }

    // The app asks for a reading as soon as the Mac wakes, usually before
    // Wi-Fi or a VPN is back. The console replay used to go out then, get no
    // answer and be dropped, leaving the readout dark until the popover opened.
    // Here the server cannot be reached for the first replay, then can.
    @MainActor
    func testConsoleReplayWaitsUntilTheServerAnswers() async throws {
        let transport = """
        window.reads = 0;
        window.heads = 0;
        window.testPercent = 43;
        window.fetch = async (input, init) => {
          if (window.offline) throw new TypeError('Load failed');
          if ((init?.method ?? input?.method ?? 'GET') === 'HEAD') {
            window.heads += 1;
            return new Response(null, {status: 404});
          }
          window.reads += 1;
          return new Response(JSON.stringify({schemaVersion:1,stale:false,providers:[{
            id:'claude',title:'Claude',order:1,rows:[{rowId:'weekly_fable',title:'Weekly (Fable)',order:1,
            aggregate:{memberCount:1,remainingPercent:window.testPercent}}]}]}));
        };
        """
        let (webView, readout, location) = try bridge(transport: transport)
        defer { readout.stop() }
        let selection = QuotaSelection(providerID: "claude", rowID: "weekly_fable")
        readout.setEnabled(true)
        let retrying = XCTestExpectation(description: "No answer asked for a quick poll retry")
        retrying.assertForOverFulfill = false
        let updated = XCTestExpectation(description: "The replay read through the console once the server answered")
        updated.assertForOverFulfill = false
        readout.onChange = {
            if readout.recovery.pending == .poll { retrying.fulfill() }
            if readout.state.presentation(for: selection).text == "18%" { updated.fulfill() }
        }
        defer { readout.onChange = nil }
        await load(webView, at: location)
        let counts = try await webView.callAsyncJavaScript("""
          await fetch('/proxy/v0/management/plugins/quota-glance/summary', {headers:{Authorization:'Bearer test-only'}});
          window.offline = true;
          await window.__quotaGlanceReadout.refresh();
          window.offline = false;
          window.testPercent = 18;
          await window.__quotaGlanceReadout.refresh();
          return [window.reads, window.heads];
          """, arguments: [:], in: nil, contentWorld: .page)
        XCTAssertEqual(counts as? [Int], [2, 1], "Nothing reached the console while the server could not be reached")
        await fulfillment(of: [retrying, updated], timeout: 10, enforceOrder: true)
    }
}

@MainActor
private final class NavigationReady: NSObject, WKNavigationDelegate {
    let finished = XCTestExpectation(description: "WebKit loaded the fixture")
    func webView(_ webView: WKWebView, didFinish navigation: WKNavigation!) { finished.fulfill() }
}
