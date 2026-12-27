// Exercise the actual Sparkle updater and the packaged app's public key without
// offering an installation or launching the dashboard.
import AppKit
import Sparkle

@MainActor
final class Probe: NSObject, SPUUpdaterDelegate {
    let feed: String
    let expectValid: Bool
    var validated = false
    var requiresArm64 = false
    init(feed: String, expectValid: Bool) {
        self.feed = feed
        self.expectValid = expectValid
    }
    func feedURLString(for updater: SPUUpdater) -> String? { feed }
    func updater(_ updater: SPUUpdater, didFinishLoading appcast: SUAppcast) {
        validated = appcast.signingValidationStatus == .succeeded
        // As Sparkle itself parsed it: Intel Macs on an older universal build skip this item.
        requiresArm64 = appcast.items.first?.hardwareRequirements.contains("arm64") == true
    }
    func updater(_ updater: SPUUpdater, didFinishUpdateCycleFor updateCheck: SPUUpdateCheck, error: Error?) {
        func matches(_ failure: NSError?, _ code: SUError) -> Bool {
            failure?.domain == SUSparkleErrorDomain && failure?.code == Int(code.rawValue)
        }
        let failure = error as NSError?
        let accepted = validated && requiresArm64 && (error == nil || matches(failure, .noUpdateError))
        // Sparkle 2.10.0's SUAppcastDriver wraps the signature verifier's
        // validation error in a parse error. Transport and XML errors differ.
        let rejected = !validated && matches(failure, .appcastParseError)
            && matches(failure?.userInfo[NSUnderlyingErrorKey] as? NSError, .validationError)
        if expectValid ? accepted : rejected {
            print(expectValid ? "Sparkle accepted the signed feed with the app's public key, and its update requires arm64." : "Sparkle rejected the altered feed.")
            exit(0)
        }
        fputs("Unexpected Sparkle feed validation result: \(String(describing: error)), requires arm64: \(requiresArm64)\n", stderr)
        exit(1)
    }
}

try MainActor.assumeIsolated {
    _ = NSApplication.shared
    let bundle = Bundle(path: CommandLine.arguments[1])!
    let probe = Probe(feed: CommandLine.arguments[2], expectValid: CommandLine.arguments[3] == "valid")
    let driver = SPUStandardUserDriver(hostBundle: bundle, delegate: nil)
    let updater = SPUUpdater(hostBundle: bundle, applicationBundle: bundle, userDriver: driver, delegate: probe)
    try updater.start()
    updater.checkForUpdateInformation()
    DispatchQueue.main.asyncAfter(deadline: .now() + 30) {
        fputs("Timed out probing the update feed.\n", stderr)
        exit(1)
    }
    withExtendedLifetime((updater, probe, driver)) { RunLoop.main.run() }
}
