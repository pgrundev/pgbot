import PGBotKit
import SwiftUI

/// First run: connect an AI provider (optional), then add a database.
@MainActor struct OnboardingView: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        Group {
            if model.settings.aiOnboardingDone || model.isAIReady { AddDatabaseStep() } else { AIStep() }
        }
        .padding(Space.xxl)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }
}

@MainActor private struct StepIndicator: View {
    let current: Int
    var body: some View {
        HStack(spacing: Space.s) {
            step(1, "Connect AI")
            Rectangle().fill(Palette.strongHairline).frame(width: 28, height: 1)
            step(2, "Add database")
        }
        .font(Typo.small)
        .accessibilityElement(children: .combine)
        .accessibilityLabel("Step \(current) of 2")
    }
    private func step(_ n: Int, _ title: String) -> some View {
        HStack(spacing: 6) {
            Text("\(n)").font(.sys(size: 11, weight: .semibold))
                .frame(width: 18, height: 18)
                .background(n == current ? Palette.primaryFill : Palette.control, in: Circle())
                .foregroundStyle(n == current ? Palette.onPrimary : Color.secondary)
            Text(title).foregroundStyle(n == current ? Color.primary : Color.secondary)
        }
    }
}

@MainActor private struct AIStep: View {
    @Environment(AppModel.self) private var model
    @State private var draft = AIConfiguration()
    @State private var key = ""
    @State private var failed = false

    var body: some View {
        VStack(spacing: Space.xl) {
            StepIndicator(current: 1)
            VStack(spacing: Space.s) {
                ElephantAvatar(color: .green, size: 56)
                Text("Give your bots a voice.").font(.sys(size: 28, weight: .semibold))
                Text("Connect the AI you already use, and PGBot will answer questions about your database in plain language, based on its own read-only findings.")
                    .font(.title3).foregroundStyle(.secondary).multilineTextAlignment(.center).frame(maxWidth: 540)
            }
            VStack(alignment: .leading, spacing: Space.l) {
                AISetupForm(draft: $draft, key: $key)
                AIPrivacyNote(ai: draft)
                if failed { Text("Couldn't save the key to the Keychain.").font(Typo.small).foregroundStyle(.red) }
                HStack {
                    Button("Skip for now") { model.settings.aiOnboardingDone = true }
                        .buttonStyle(.link)
                        .help("Health checks, metrics, logs and PSQL mode work without AI. You can connect one later in Settings.")
                    Spacer()
                    Button {
                        failed = !model.completeAISetup(draft, key: key, allowSharing: true)
                    } label: {
                        Text(draft.isLocal ? "Continue" : "Allow and Continue").padding(.horizontal, Space.s).frame(height: 28)
                    }
                    .buttonStyle(.borderedProminent).controlSize(.large)
                    .keyboardShortcut(.defaultAction)
                    .disabled(!AISetupRules.canSave(draft, key: key, hasSavedKey: model.hasAPIKey(draft.provider)))
                }
            }
            .padding(Space.xl)
            .frame(maxWidth: 600)
            .background(Palette.card, in: RoundedRectangle(cornerRadius: Radius.card))
            .overlay(RoundedRectangle(cornerRadius: Radius.card).strokeBorder(Palette.hairline))

            Button("Explore with sample data") { model.setDemoMode(true) }.buttonStyle(.link).font(.callout)
        }
        .onAppear { draft = model.settings.ai }
    }
}

@MainActor private struct AddDatabaseStep: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        VStack(spacing: Space.xl) {
            StepIndicator(current: 2)
            HStack(spacing: -10) {
                ElephantAvatar(color: .blue, size: 56).rotationEffect(.degrees(-8))
                ElephantAvatar(color: .green, size: 72).zIndex(1)
                ElephantAvatar(color: .orange, size: 56).rotationEffect(.degrees(8))
            }
            VStack(spacing: Space.s) {
                Text("Meet your first database bot.").font(.sys(size: 28, weight: .semibold))
                Text("Connect a PostgreSQL database and PGBot will analyze its health, identify potential issues, and help you understand what to improve.")
                    .font(.title3).foregroundStyle(.secondary).multilineTextAlignment(.center).frame(maxWidth: 520)
            }
            Button { model.showingAddDatabase = true } label: {
                Label("Add database", systemImage: "plus").font(.headline).padding(.horizontal, Space.l).frame(height: 36)
            }
            .buttonStyle(.borderedProminent).controlSize(.large)
            .keyboardShortcut(.defaultAction)

            aiStatus

            Text("Works with local PostgreSQL, Supabase, Neon, AWS RDS & Aurora, Google Cloud SQL, Azure, Render, Railway, PGBox and self-hosted servers.")
                .font(.callout).foregroundStyle(.tertiary).multilineTextAlignment(.center).frame(maxWidth: 520)
            Button("Explore with sample data") { model.setDemoMode(true) }.buttonStyle(.link).font(.callout)
        }
    }

    @ViewBuilder private var aiStatus: some View {
        if model.isAIReady {
            Label("AI: \(model.settings.ai.displayName)", systemImage: "sparkles").font(Typo.small).foregroundStyle(.secondary)
        } else {
            Button { model.settings.aiOnboardingDone = false } label: {
                Label("AI not connected. Connect now", systemImage: "sparkles").font(Typo.small)
            }
            .buttonStyle(.link)
        }
    }
}
