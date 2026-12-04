import PGBotKit
import SwiftUI

enum AppInfo {
    static var version: String { Bundle.main.infoDictionary?["CFBundleShortVersionString"] as? String ?? "development" }
    static var build: String? { Bundle.main.infoDictionary?["CFBundleVersion"] as? String }
    static let docs = URL(string: "https://pgbot.dev")!
    static let repo = URL(string: "https://github.com/pgrundev/pgbot")!
    static let issues = URL(string: "https://github.com/pgrundev/pgbot/issues/new")!
    static let license = URL(string: "https://github.com/pgrundev/pgbot/blob/main/LICENSE")!
    static let releases = URL(string: "https://github.com/pgrundev/pgbot/releases")!
}

/// PGBot → About PGBot.
@MainActor struct AboutView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.openWindow) private var openWindow

    var body: some View {
        VStack(spacing: Space.l) {
            PGBotLogo(size: 84)
            VStack(spacing: Space.xs) {
                Text("PGBot").font(.system(size: 24, weight: .semibold))
                Text("Every PostgreSQL database deserves its own intelligent assistant.")
                    .foregroundStyle(.secondary).multilineTextAlignment(.center)
                    .fixedSize(horizontal: false, vertical: true)
            }
            Grid(alignment: .leading, horizontalSpacing: Space.m, verticalSpacing: Space.xs) {
                GridRow {
                    Text("Version").foregroundStyle(.secondary)
                    Text(versionLine).textSelection(.enabled)
                }
                GridRow {
                    Text("Engine").foregroundStyle(.secondary)
                    Text(model.engineVersion ?? model.engineProblem?.title ?? "…").textSelection(.enabled)
                }
                GridRow {
                    Text("AI").foregroundStyle(.secondary)
                    Text(model.isAIReady ? model.settings.ai.provider.label : "Not connected")
                }
            }
            .font(Typo.small)

            Label("Runs on your Mac. Read-only checks. No analytics.", systemImage: "lock.shield")
                .font(Typo.small).foregroundStyle(.secondary)

            HStack(spacing: Space.m) {
                Button("Privacy Policy") { openWindow(id: "privacy") }
                Link("Documentation", destination: AppInfo.docs)
                Link("Release Notes", destination: AppInfo.releases)
            }
            HStack(spacing: Space.m) {
                Link("GitHub", destination: AppInfo.repo)
                Link("Report an Issue", destination: AppInfo.issues)
                Link("License", destination: AppInfo.license)
            }
            .font(Typo.small)

            Text("Apache-2.0 · Made for PostgreSQL. PostgreSQL is a trademark of the PostgreSQL Community Association.")
                .font(Typo.micro).foregroundStyle(.tertiary).multilineTextAlignment(.center)
                .fixedSize(horizontal: false, vertical: true)
        }
        .padding(Space.xl)
        .frame(width: 440)
    }

    private var versionLine: String {
        if let b = AppInfo.build, b != AppInfo.version { return "\(AppInfo.version) (\(b))" }
        return AppInfo.version
    }
}

/// Help → Privacy Policy. The text lives in PGBotKit.PrivacyPolicy (and PRIVACY.md).
@MainActor struct PrivacyPolicyView: View {
    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: Space.l) {
                VStack(alignment: .leading, spacing: Space.xs) {
                    Text("Privacy Policy").font(.system(size: 22, weight: .semibold))
                    Text("Version \(PrivacyPolicy.version) · effective \(PrivacyPolicy.effectiveDate)")
                        .font(Typo.small).foregroundStyle(.secondary)
                }
                Text(PrivacyPolicy.summary).font(Typo.bodyEmphasis).fixedSize(horizontal: false, vertical: true)
                ForEach(PrivacyPolicy.sections) { section in
                    VStack(alignment: .leading, spacing: Space.s) {
                        Text(section.title).font(Typo.title)
                        ForEach(section.points, id: \.self) { point in
                            HStack(alignment: .firstTextBaseline, spacing: Space.s) {
                                Text("•").foregroundStyle(.secondary)
                                Text(point).fixedSize(horizontal: false, vertical: true)
                            }
                        }
                    }
                }
            }
            .font(Typo.body)
            .textSelection(.enabled)
            .padding(Space.xl)
            .frame(maxWidth: 640, alignment: .leading)
            .frame(maxWidth: .infinity)
        }
        .frame(minWidth: 520, idealWidth: 640, minHeight: 420, idealHeight: 640)
        .background(Palette.canvas)
    }
}
