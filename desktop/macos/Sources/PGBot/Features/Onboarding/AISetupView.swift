import PGBotKit
import SwiftUI

/// Choose an AI provider and paste a key. Shared by onboarding, the sheet shown
/// when chat needs AI, and Settings. The key goes straight to the Keychain.
@MainActor struct AISetupForm: View {
    @Environment(AppModel.self) private var model
    @Binding var draft: AIConfiguration
    @Binding var key: String

    private var provider: AIProviderKind { draft.provider }
    private var hasSavedKey: Bool { model.hasAPIKey(provider) }

    var body: some View {
        VStack(alignment: .leading, spacing: Space.l) {
            providerGrid
            if provider.needsKey && !draft.isLocal { keyField }
            if provider.editableBaseURL { endpointField }
            modelField
            testRow
        }
        .onChange(of: draft) { _, _ in test = nil; testing?.cancel(); testing = nil }
        .onChange(of: key) { _, _ in test = nil; testing?.cancel(); testing = nil }
    }

    // MARK: Test

    @State private var test: AICheckResult?
    @State private var testing: Task<Void, Never>?

    private var canTest: Bool { AISetupRules.canSave(draft, key: key, hasSavedKey: hasSavedKey) }

    private var testRow: some View {
        HStack(alignment: .firstTextBaseline, spacing: Space.s) {
            Button {
                let d = draft, k = key
                testing = Task {
                    let r = await model.testAI(d, key: k)
                    if !Task.isCancelled { test = r; testing = nil }
                }
            } label: {
                if testing != nil {
                    HStack(spacing: 6) { ProgressView().controlSize(.small); Text("Testing…") }
                } else {
                    Label(provider.needsKey && !draft.isLocal ? "Test key" : "Test connection", systemImage: "bolt.horizontal.circle")
                }
            }
            .disabled(!canTest || testing != nil)
            .help("Sends a one-word test prompt to \(draft.destinationDescription). No database data is sent.")
            if let test {
                Label(test.summary, systemImage: test.ok ? "checkmark.circle.fill" : "xmark.octagon.fill")
                    .font(Typo.small)
                    .foregroundStyle(test.ok ? Color.green : (test.keyAccepted ? Color.orange : Color.red))
                    .fixedSize(horizontal: false, vertical: true)
                    .textSelection(.enabled)
                    .accessibilityLabel(test.summary)
            } else if testing == nil {
                Text("Optional. Sends only a one-word prompt, no database data.").font(Typo.micro).foregroundStyle(.secondary)
            }
            Spacer(minLength: 0)
        }
    }

    // MARK: Provider

    private var providerGrid: some View {
        VStack(alignment: .leading, spacing: Space.s) {
            LazyVGrid(columns: Array(repeating: GridItem(.flexible(), spacing: Space.s), count: 3), spacing: Space.s) {
                ForEach(AIProviderKind.featured) { p in card(p) }
            }
            Menu {
                ForEach(AIProviderKind.allCases.filter { !AIProviderKind.featured.contains($0) }) { p in
                    Button { select(p) } label: {
                        if p == provider { Label("\(p.label): \(p.blurb)", systemImage: "checkmark") } else { Text("\(p.label): \(p.blurb)") }
                    }
                }
            } label: {
                let other = !AIProviderKind.featured.contains(provider)
                Label(other ? "\(provider.label) (change)" : "More: DeepSeek, Mistral, Groq, custom endpoint",
                      systemImage: other ? "checkmark.circle.fill" : "ellipsis.circle")
                    .font(Typo.small)
            }
            .menuStyle(.borderlessButton).menuIndicator(.hidden).fixedSize()
        }
    }

    private func card(_ p: AIProviderKind) -> some View {
        let on = p == provider
        return Button { select(p) } label: {
            VStack(alignment: .leading, spacing: 3) {
                HStack(spacing: 6) {
                    Text(p.shortLabel).font(Typo.bodyEmphasis)
                    Spacer(minLength: 0)
                    if model.hasAPIKey(p) {
                        Image(systemName: "key.fill").font(.system(size: 10)).foregroundStyle(.secondary).help("Key saved")
                    }
                    if on { Image(systemName: "checkmark.circle.fill").foregroundStyle(Theme.accent) }
                }
                Text(p.blurb).font(Typo.micro).foregroundStyle(.secondary).lineLimit(1)
            }
            .padding(.horizontal, Space.m).padding(.vertical, 10)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(on ? Palette.floatingHover : Palette.floating, in: RoundedRectangle(cornerRadius: 12))
            .overlay(RoundedRectangle(cornerRadius: 12).strokeBorder(on ? Theme.accent : Palette.hairline, lineWidth: on ? 1.5 : 1))
            .contentShape(RoundedRectangle(cornerRadius: 12))
        }
        .buttonStyle(.plain)
        .accessibilityLabel("\(p.label), \(p.blurb)")
        .accessibilityAddTraits(on ? .isSelected : [])
    }

    private func select(_ p: AIProviderKind) {
        guard p != draft.provider else { return }
        draft = AIConfiguration(provider: p)
        key = ""
    }

    // MARK: Key

    private var keyField: some View {
        VStack(alignment: .leading, spacing: 6) {
            HStack {
                Text("\(provider.label) API key").font(Typo.smallEmphasis)
                Spacer()
                if let url = provider.keyPageURL {
                    Link(destination: url) { Label("Get a key", systemImage: "arrow.up.right").font(Typo.small) }
                }
            }
            SecureField("API key", text: $key, prompt: Text(hasSavedKey ? "Saved in Keychain. Paste to replace" : provider.keyPlaceholder))
                .textFieldStyle(.roundedBorder).font(.sys(size: 13, design: .monospaced))
                .accessibilityLabel("\(provider.label) API key")
            if let owner = provider.mismatchedKeyOwner(key) {
                HStack(spacing: 6) {
                    Image(systemName: "exclamationmark.triangle.fill").foregroundStyle(.orange)
                    Text("This looks like a \(owner.label) key.").font(Typo.small)
                    Button("Use \(owner.shortLabel)") {
                        let k = key
                        draft = AIConfiguration(provider: owner); key = k
                    }
                    .buttonStyle(.link).font(Typo.small)
                }
            } else if hasSavedKey && key.isEmpty {
                Label("Key saved in your Keychain", systemImage: "checkmark.seal.fill").font(Typo.small).foregroundStyle(.green)
            } else {
                Text("Stored only in your macOS Keychain on this Mac. Never synced, never logged.")
                    .font(Typo.micro).foregroundStyle(.secondary)
            }
        }
    }

    // MARK: Endpoint & model

    private var endpointField: some View {
        VStack(alignment: .leading, spacing: 6) {
            Text("Endpoint").font(Typo.smallEmphasis)
            TextField("Endpoint", text: $draft.baseURL, prompt: Text(provider.defaultBaseURL ?? "https://…/v1"))
                .textFieldStyle(.roundedBorder).font(.sys(size: 13, design: .monospaced))
            if provider == .ollama {
                Text("Install Ollama, then run `ollama pull \(draft.effectiveModel ?? "llama3.1")`. Nothing leaves this Mac.")
                    .font(Typo.micro).foregroundStyle(.secondary)
            } else if draft.isLocal {
                Text("A local endpoint: nothing leaves this Mac, and no key is needed.").font(Typo.micro).foregroundStyle(.secondary)
            }
        }
    }

    private var modelField: some View {
        HStack {
            Text("Model").font(Typo.smallEmphasis)
            Spacer()
            if provider.suggestedModels.isEmpty {
                TextField("Model", text: $draft.model, prompt: Text("model id")).textFieldStyle(.roundedBorder).frame(width: 220)
            } else {
                Picker("Model", selection: $draft.model) {
                    Text("Default\(provider.defaultModel.map { " (\($0))" } ?? "")").tag("")
                    ForEach(provider.suggestedModels.filter { $0 != provider.defaultModel }, id: \.self) { Text($0).tag($0) }
                    if !draft.model.isEmpty && !provider.suggestedModels.contains(draft.model) { Text(draft.model).tag(draft.model) }
                }
                .labelsHidden().fixedSize()
            }
        }
    }
}

extension AIConfiguration {
    /// What a consent line should say goes to this provider.
    var destinationDescription: String {
        let host = effectiveBaseURL.flatMap { URL(string: $0)?.host }
        return provider.label + (host.map { " (\($0))" } ?? "")
    }
}

/// Validation shared by every place the form appears.
@MainActor enum AISetupRules {
    static func canSave(_ draft: AIConfiguration, key: String, hasSavedKey: Bool) -> Bool {
        let k = AIProviderKind.normalizeKey(key)
        if draft.provider.mismatchedKeyOwner(k) != nil { return false }
        return draft.isReady(hasKey: hasSavedKey || !k.isEmpty)
    }
}

/// What's shared, stated next to the button that agrees to it.
@MainActor struct AIPrivacyNote: View {
    let ai: AIConfiguration
    @Environment(\.openWindow) private var openWindow
    var body: some View {
        if ai.isLocal {
            Label("Everything stays on this Mac.", systemImage: "lock.shield").font(Typo.small).foregroundStyle(.secondary)
        } else {
            VStack(alignment: .leading, spacing: 4) {
                Label("When you ask, PGBot sends the database's findings (the PII-free `pgbot inspect` report) and your question to \(ai.destinationDescription).",
                      systemImage: "hand.raised")
                Label("Never sent: passwords, connection strings or table contents.", systemImage: "checkmark.shield")
                Button("Privacy Policy") { openWindow(id: "privacy") }
                    .buttonStyle(.link).padding(.leading, 22)
            }
            .font(Typo.small).foregroundStyle(.secondary)
            .fixedSize(horizontal: false, vertical: true)
        }
    }
}

/// Shown when a question needs AI and none is set up. Saving answers it.
@MainActor struct AISetupSheet: View {
    @Environment(AppModel.self) private var model
    @State private var draft = AIConfiguration()
    @State private var key = ""
    @State private var failed = false

    var body: some View {
        VStack(alignment: .leading, spacing: Space.l) {
            VStack(alignment: .leading, spacing: 4) {
                Label("Connect an AI provider", systemImage: "sparkles").font(.title3.weight(.semibold))
                Text("PGBot answers in plain language with your own AI key, grounded on this database's findings. The + menu and PSQL mode work without one.")
                    .foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
            }
            AISetupForm(draft: $draft, key: $key)
            AIPrivacyNote(ai: draft)
            if failed { Text("Couldn't save the key to the Keychain.").font(Typo.small).foregroundStyle(.red) }
            HStack {
                Button("Settings…") { model.cancelAISetup(); openAppSettings(tab: "ai") }.buttonStyle(.link)
                Spacer()
                Button("Not now", role: .cancel) { model.cancelAISetup() }.keyboardShortcut(.cancelAction)
                Button(draft.isLocal ? "Save and Ask" : "Allow and Ask") {
                    failed = !model.completeAISetup(draft, key: key, allowSharing: true)
                }
                .keyboardShortcut(.defaultAction).buttonStyle(.borderedProminent)
                .disabled(!AISetupRules.canSave(draft, key: key, hasSavedKey: model.hasAPIKey(draft.provider)))
            }
        }
        .padding(Space.xl).frame(width: 560)
        .onAppear { draft = model.settings.ai }
    }
}
