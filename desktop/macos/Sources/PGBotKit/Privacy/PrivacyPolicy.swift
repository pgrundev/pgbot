import Foundation

/// The desktop app's privacy policy, shown in the app (Help → Privacy Policy,
/// About, Settings → Privacy & Security). desktop/macos/PRIVACY.md carries the
/// same text; a check keeps the two in step.
///
/// Every statement here must stay true of the code: when behaviour changes
/// (a new network call, a new kind of stored data), change this first.
public enum PrivacyPolicy {
    public static let effectiveDate = "2026-12-03"
    public static let version = "1.0"

    public struct Section: Sendable, Identifiable {
        public let title: String
        public let points: [String]
        public var id: String { title }
    }

    public static let summary =
        "PGBot runs on your Mac. No account is required, and PGBot collects nothing about you or your databases. Data leaves your Mac only where you send it: to your databases, to the AI provider you choose when you ask a question, and to the sign-in service if you sign in."

    public static let sections: [Section] = [
        Section(title: "What stays on your Mac", points: [
            "Database bots, conversations, findings history and settings are stored in ~/Library/Application Support/PGBot (a SQLite file and the engine's state folder).",
            "Database passwords and AI API keys are stored in the macOS Keychain on this Mac. They are never written to the SQLite file, to logs or to command lines.",
            "PGBot writes no log files. Error messages shown in the app are scrubbed of passwords and keys.",
        ]),
        Section(title: "Your databases", points: [
            "PGBot connects only to the databases you add, using the role you give it. Its checks read statistics and catalog views, not the contents of your tables.",
            "PSQL mode runs only the statements you type, inside a READ ONLY transaction, and shows the results on this Mac. Those results are not sent to an AI provider.",
            "PGBot never executes a destructive statement automatically.",
        ]),
        Section(title: "AI answers (optional)", points: [
            "AI is off until you connect a provider with your own key. PGBot has no AI service of its own.",
            "When you ask a question, PGBot sends your question and the database's findings report to the provider you chose. The report holds statistics, object names and normalized query text without literal values.",
            "Never sent to an AI provider: passwords, connection strings, API keys of other providers, or table contents.",
            "Before the first question goes to a provider outside this Mac, PGBot asks for your permission for that provider and endpoint. You can revoke it in Settings → AI Providers.",
            "The provider's own privacy policy and data retention apply to what it receives. A local model (Ollama, or an endpoint on localhost) keeps everything on this Mac.",
        ]),
        Section(title: "What PGBot does not collect", points: [
            "No analytics, usage statistics, crash reports or tracking. PGBot makes no network calls other than to your databases, the AI provider you configure, and the sign-in service below when you use it.",
            "No advertising, and nothing is sold or shared.",
        ]),
        Section(title: "Sign-in (optional)", points: [
            "You can use PGBot with a local profile and no account.",
            "If you sign in with Google or GitHub, the sign-in service receives your name, email address and avatar from that provider to create your PGBot account. Sign-in tokens are kept in the Keychain.",
        ]),
        Section(title: "Links", points: [
            "Links in the app (documentation, provider key pages, GitHub) open in your browser, where those sites' own policies apply.",
        ]),
        Section(title: "Removing your data", points: [
            "Settings → Privacy & Security → Delete All Local Data removes every bot, conversation, setting, saved password and API key from this Mac. Your databases are not touched.",
            "Removing a single database bot deletes its history and saved password.",
        ]),
        Section(title: "Changes and contact", points: [
            "Changes to this policy are listed in the repository's history and shown with a new effective date.",
            "Questions: open an issue at github.com/pgrundev/pgbot.",
        ]),
    ]

    /// The policy as Markdown (what PRIVACY.md contains).
    public static var markdown: String {
        var s = "# PGBot for macOS — Privacy Policy\n\nVersion \(version), effective \(effectiveDate).\n\n\(summary)\n"
        for section in sections {
            s += "\n## \(section.title)\n\n"
            s += section.points.map { "- \($0)" }.joined(separator: "\n") + "\n"
        }
        return s
    }
}
