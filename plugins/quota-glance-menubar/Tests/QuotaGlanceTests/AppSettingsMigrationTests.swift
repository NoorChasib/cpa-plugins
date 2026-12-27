import Foundation
import GlanceCore
import XCTest
@testable import QuotaGlance

final class AppSettingsMigrationTests: XCTestCase {
    private var suites: [String] = []

    private func defaults() -> UserDefaults {
        let name = "QuotaGlanceMigration.\(UUID().uuidString)"
        suites.append(name)
        return UserDefaults(suiteName: name)!
    }

    override func tearDown() {
        for name in suites { UserDefaults().removePersistentDomain(forName: name) }
        suites = []
        super.tearDown()
    }

    private let fable = QuotaSelection(providerID: "claude", rowID: "weekly_fable")

    func testPercentUserKeepsTheSameItemAndTheOldKey() throws {
        let store = defaults()
        store.set("https://quota.example.com/app", forKey: "dashboardURL")
        store.set(try JSONEncoder().encode(fable), forKey: "menuBarQuota")
        let settings = AppSettings(defaults: store)
        XCTAssertEqual(settings.readout, MenuBarReadout(style: .percent, windows: [fable], badge: .always, showsAppIcon: true))
        XCTAssertNotNil(store.data(forKey: "menuBarReadout"), "The migration is written back at once")
        XCTAssertNotNil(store.data(forKey: "menuBarQuota"), "0.3.1 still finds its key after a downgrade")
    }

    func testIconOnlyUserStaysIconOnly() {
        let store = defaults()
        store.set("https://quota.example.com/app", forKey: "dashboardURL")
        let settings = AppSettings(defaults: store)
        XCTAssertEqual(settings.readout.style, .iconOnly)
        XCTAssertEqual(settings.readout.windows, MenuBarReadout.defaultWindows)
        XCTAssertTrue(settings.readout.showsAppIcon)
    }

    func testNewInstallKeepsLetteredPairAfterSavingAURLAndRelaunching() throws {
        let store = defaults()
        let first = AppSettings(defaults: store)
        XCTAssertEqual(first.readout, .newInstall)
        first.save(try DashboardLocation("https://quota.example.com/app"))
        let relaunched = AppSettings(defaults: store)
        XCTAssertEqual(relaunched.readout.style, .letteredPair, "A saved URL must not turn a new install into Icon only")
        XCTAssertEqual(relaunched.readout, .newInstall)
    }

    // Earlier versions accepted a Management API address. It is never loaded,
    // but Settings shows it with the reason instead of an empty field.
    func testRefusedStoredURLStaysReadableAndSaved() throws {
        let store = defaults()
        XCTAssertNil(AppSettings(defaults: store).storedURLText, "A new install has nothing saved")
        let refused = "https://quota.example.com/v0/management/plugins/quota-glance/app"
        store.set(refused, forKey: "dashboardURL")
        let settings = AppSettings(defaults: store)
        XCTAssertNil(settings.location)
        XCTAssertEqual(settings.storedURLText, refused)
        XCTAssertThrowsError(try DashboardLocation(settings.storedURLText ?? "")) { error in
            XCTAssertEqual(error as? DashboardLocation.ValidationError, .managementRoute)
        }
        XCTAssertEqual(store.string(forKey: "dashboardURL"), refused, "Reading it neither deletes nor rewrites it")

        let location = try DashboardLocation("https://quota.example.com/v0/resource/plugins/quota-glance/app")
        settings.save(location)
        XCTAssertEqual(settings.storedURLText, location.url.absoluteString)
        XCTAssertEqual(settings.location, location)
    }

    func testStoredReadoutIsNotMigratedAgain() throws {
        let store = defaults()
        let chosen = MenuBarReadout(style: .splitPill, windows: [fable], badge: .whenProvidersDiffer, showsAppIcon: false)
        let original = Data("""
        {"style":"splitPill","windows":[{"providerID":"claude","rowID":"weekly_fable"}],
         "badge":"whenProvidersDiffer","showsAppIcon":false,"futureOption":{"keep":true}}
        """.utf8)
        store.set(original, forKey: "menuBarReadout")
        store.set(try JSONEncoder().encode(QuotaSelection(providerID: "codex", rowID: "weekly")), forKey: "menuBarQuota")
        XCTAssertEqual(AppSettings(defaults: store).readout, chosen)
        XCTAssertEqual(store.data(forKey: "menuBarReadout"), original, "Reading a stored choice must preserve future fields")
    }

    func testStackedStylesAreStoredAndReadBack() throws {
        for style in [ReadoutStyle.stackedPair, .stackedPill] {
            let store = defaults()
            let settings = AppSettings(defaults: store)
            let chosen = MenuBarReadout(style: style, windows: [fable], badge: .off, showsAppIcon: true)
            settings.readout = chosen
            XCTAssertEqual(AppSettings(defaults: store).readout, chosen, "\(style) survives a relaunch")
            XCTAssertEqual(MenuBarReadout.resolve(stored: store.data(forKey: MenuBarReadout.storageKey), legacySelection: nil,
                                                  hasDashboardURL: false).migrated, false, "\(style) is read as stored")
        }
    }

    private func codexRows() throws -> [QuotaWindow] {
        try JSONDecoder().decode(QuotaReadoutSnapshot.self, from: Data("""
        {"stale":false,"windows":[
          {"selection":{"providerID":"codex","rowID":"session"},"title":"Codex · Session","remainingPercent":88},
          {"selection":{"providerID":"codex","rowID":"weekly"},"title":"Codex · Weekly","remainingPercent":66}]}
        """.utf8)).windows
    }

    func testSavingFromSettingsOpenDuringAdoptionKeepsTheAdoptedWindows() throws {
        // A new install on a Codex-only dashboard, with Settings open when the
        // first summary arrives. Settings' draft must follow the adoption, or
        // Save would write the Claude pair back and adoption never runs again.
        let store = defaults()
        let settings = AppSettings(defaults: store)
        let location = try DashboardLocation("https://quota.example.com/app")
        settings.save(location)
        var draft = settings.readout
        draft.style = .splitPill
        let codex = try codexRows()
        XCTAssertTrue(settings.adoptFirstSummary(codex))
        draft = draft.followingAdoptedWindows(settings.readout.windows)
        settings.save(location, readout: draft)
        XCTAssertEqual(settings.readout.windows, codex.map(\.selection))
        XCTAssertEqual(settings.readout.style, .splitPill)
        XCTAssertFalse(settings.adoptFirstSummary(codex), "Adoption runs once per dashboard")
        XCTAssertEqual(AppSettings(defaults: store).readout.windows, codex.map(\.selection))
    }

    func testFirstSummaryWithoutClaudeAdoptsItsFirstProviderOnce() throws {
        let store = defaults()
        let settings = AppSettings(defaults: store)
        settings.save(try DashboardLocation("https://quota.example.com/app"))
        let rows = try codexRows()
        XCTAssertTrue(settings.adoptFirstSummary(rows))
        XCTAssertEqual(settings.readout.windows.map(\.providerID), ["codex", "codex"])
        // Later summaries never rewrite the choice, even back to the default pair.
        settings.readout = .newInstall
        XCTAssertFalse(settings.adoptFirstSummary(rows))
        XCTAssertEqual(settings.readout, .newInstall)
    }

    func testReturningToADashboardStartsFreshWhetherOrNotTheOtherDashboardLoaded() throws {
        let first = try DashboardLocation("https://first.example.com/app")
        let second = try DashboardLocation("https://second.example.com/app")
        let rows = try codexRows()
        for otherLoaded in [false, true] {
            let store = defaults()
            let settings = AppSettings(defaults: store)
            settings.save(first)
            XCTAssertTrue(settings.adoptFirstSummary(rows))
            settings.save(second)
            if otherLoaded { XCTAssertTrue(settings.adoptFirstSummary(rows)) }
            settings.save(first)
            XCTAssertEqual(settings.readout.windows, MenuBarReadout.defaultWindows)
            XCTAssertFalse(settings.adoptFirstSummary([]), "An empty roster does not use up adoption")
            XCTAssertTrue(settings.adoptFirstSummary(rows), "Other dashboard loaded: \(otherLoaded)")
            XCTAssertEqual(settings.readout.windows, rows.map(\.selection))
            settings.save(first, readout: .newInstall)
            let relaunched = AppSettings(defaults: store)
            XCTAssertFalse(relaunched.adoptFirstSummary(rows), "Re-saving the same URL or relaunching keeps the user's choice")
            XCTAssertEqual(relaunched.readout, .newInstall)
        }
    }
}
