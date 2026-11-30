import Foundation

/// AI providers the engine's `internal/ai` already speaks. The app only chooses
/// and configures one; every model call is made by the engine (`pgbot ask`,
/// `pgbot sql explain --ai`), grounded on deterministic findings.
///
/// DeepSeek, Mistral and Groq are presets of the engine's `openai-compatible`
/// client: the same wire format with a fixed endpoint and default model.
public enum AIProviderKind: String, Codable, Sendable, CaseIterable, Identifiable {
    case anthropic, openai, gemini, xai, openrouter, deepseek, mistral, groq, openaiCompatible, ollama
    public var id: String { rawValue }

    public var label: String {
        switch self {
        case .anthropic: "Anthropic Claude"
        case .openai: "OpenAI"
        case .gemini: "Google Gemini"
        case .xai: "xAI Grok"
        case .openrouter: "OpenRouter"
        case .deepseek: "DeepSeek"
        case .mistral: "Mistral"
        case .groq: "Groq"
        case .openaiCompatible: "OpenAI-compatible endpoint"
        case .ollama: "Ollama (local)"
        }
    }

    /// Short name for compact UI (onboarding cards, the composer).
    public var shortLabel: String {
        switch self {
        case .anthropic: "Claude"
        case .openai: "OpenAI"
        case .gemini: "Gemini"
        case .xai: "Grok"
        case .openrouter: "OpenRouter"
        case .deepseek: "DeepSeek"
        case .mistral: "Mistral"
        case .groq: "Groq"
        case .openaiCompatible: "Custom"
        case .ollama: "Ollama"
        }
    }

    public var blurb: String {
        switch self {
        case .anthropic: "Claude Opus, Sonnet, Haiku"
        case .openai: "GPT models"
        case .gemini: "Gemini Pro and Flash"
        case .xai: "Grok models"
        case .openrouter: "One key, hundreds of models"
        case .deepseek: "DeepSeek Chat and Reasoner"
        case .mistral: "Mistral Large and Small"
        case .groq: "Fast open models"
        case .openaiCompatible: "vLLM, LM Studio, Together, any /v1 API"
        case .ollama: "Runs on this Mac, no key"
        }
    }

    /// Providers shown as cards first; the rest sit under "More".
    public static let featured: [AIProviderKind] = [.anthropic, .openai, .gemini, .xai, .openrouter, .ollama]

    /// PGBOT_AI_PROVIDER value (internal/ai/resolve.go).
    public var engineName: String {
        switch self {
        case .anthropic: "anthropic"
        case .openai: "openai"
        case .gemini: "gemini"
        case .xai: "xai"
        case .openrouter: "openrouter"
        case .deepseek, .mistral, .groq, .openaiCompatible: "openai-compatible"
        case .ollama: "ollama"
        }
    }

    public var needsKey: Bool { self != .ollama }
    /// The user must type an endpoint (no preset).
    public var needsBaseURL: Bool { self == .openaiCompatible }
    /// The endpoint can be edited (custom servers, Ollama on another port).
    public var editableBaseURL: Bool { self == .openaiCompatible || self == .ollama }

    public var defaultBaseURL: String? {
        switch self {
        case .ollama: "http://localhost:11434/v1"
        case .deepseek: "https://api.deepseek.com/v1"
        case .mistral: "https://api.mistral.ai/v1"
        case .groq: "https://api.groq.com/openai/v1"
        default: nil
        }
    }

    /// Model sent when the user picks none. Needed where the engine's own
    /// default (an OpenAI model id) would be wrong for the endpoint.
    public var defaultModel: String? {
        switch self {
        case .openrouter: "openrouter/auto"
        case .deepseek: "deepseek-chat"
        case .mistral: "mistral-large-latest"
        case .groq: "llama-3.3-70b-versatile"
        case .ollama: "llama3.1"
        default: nil
        }
    }

    public var suggestedModels: [String] {
        switch self {
        case .anthropic: ["claude-opus-5-5", "claude-sonnet-5-5", "claude-haiku-5-5"]
        case .openai: ["gpt-5.6-terra", "gpt-5", "gpt-5-mini"]
        case .gemini: ["gemini-flash-latest", "gemini-2.5-pro"]
        case .xai: ["grok-4.6", "grok-4"]
        case .openrouter: ["openrouter/auto", "anthropic/claude-sonnet-5-5", "openai/gpt-5", "google/gemini-2.5-pro"]
        case .deepseek: ["deepseek-chat", "deepseek-reasoner"]
        case .mistral: ["mistral-large-latest", "mistral-small-latest"]
        case .groq: ["llama-3.3-70b-versatile", "openai/gpt-oss-120b"]
        case .openaiCompatible: []
        case .ollama: ["llama3.1", "qwen2.5"]
        }
    }

    /// Where the user creates a key.
    public var keyPageURL: URL? {
        switch self {
        case .anthropic: URL(string: "https://console.anthropic.com/settings/keys")
        case .openai: URL(string: "https://platform.openai.com/api-keys")
        case .gemini: URL(string: "https://aistudio.google.com/apikey")
        case .xai: URL(string: "https://console.x.ai")
        case .openrouter: URL(string: "https://openrouter.ai/keys")
        case .deepseek: URL(string: "https://platform.deepseek.com/api_keys")
        case .mistral: URL(string: "https://console.mistral.ai/api-keys")
        case .groq: URL(string: "https://console.groq.com/keys")
        case .ollama: URL(string: "https://ollama.com/download")
        case .openaiCompatible: nil
        }
    }

    public var keyPlaceholder: String {
        switch self {
        case .anthropic: "sk-ant-…"
        case .openai: "sk-…"
        case .gemini: "AIza…"
        case .xai: "xai-…"
        case .openrouter: "sk-or-…"
        case .groq: "gsk_…"
        default: "Paste your key"
        }
    }

    /// The provider a pasted key unmistakably belongs to, from its prefix.
    /// Only distinctive prefixes count: a bare `sk-` could be OpenAI, DeepSeek
    /// or a custom server, so it identifies nothing.
    public static func detect(fromKey raw: String) -> AIProviderKind? {
        let k = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        if k.hasPrefix("sk-ant-") { return .anthropic }
        if k.hasPrefix("sk-or-") { return .openrouter }
        if k.hasPrefix("sk-proj-") || k.hasPrefix("sk-svcacct-") { return .openai }
        if k.hasPrefix("AIza") { return .gemini }
        if k.hasPrefix("xai-") { return .xai }
        if k.hasPrefix("gsk_") { return .groq }
        return nil
    }

    /// A pasted key that clearly belongs to another provider: sending it would
    /// fail, and it would hand one vendor's key to another.
    public func mismatchedKeyOwner(_ key: String) -> AIProviderKind? {
        guard let owner = Self.detect(fromKey: key), owner != self, self != .openaiCompatible else { return nil }
        return owner
    }

    /// Trims what a copy from a web console typically carries along.
    public static func normalizeKey(_ raw: String) -> String {
        raw.trimmingCharacters(in: .whitespacesAndNewlines.union(CharacterSet(charactersIn: "\"'")))
    }
}

public struct AIConfiguration: Codable, Sendable, Equatable {
    public var provider: AIProviderKind
    public var model: String
    public var baseURL: String
    public init(provider: AIProviderKind = .anthropic, model: String = "", baseURL: String = "") {
        self.provider = provider; self.model = model; self.baseURL = baseURL
    }

    public var effectiveBaseURL: String? {
        let b = baseURL.trimmingCharacters(in: .whitespaces)
        return b.isEmpty || !provider.editableBaseURL ? provider.defaultBaseURL : b
    }

    public var effectiveModel: String? {
        let m = model.trimmingCharacters(in: .whitespaces)
        return m.isEmpty ? provider.defaultModel : m
    }

    /// Name shown next to answers and in the composer.
    public var displayName: String { effectiveModel ?? provider.label }

    /// True when the request never leaves this Mac — matches ai.Local's notion
    /// closely enough to choose consent wording (the engine re-checks).
    public var isLocal: Bool {
        guard let b = effectiveBaseURL, let host = URL(string: b)?.host?.lowercased() else { return false }
        return host == "localhost" || host == "127.0.0.1" || host == "::1" || host.hasSuffix(".local")
    }

    /// Everything but the key is in place (an endpoint where one is required).
    public var hasEndpoint: Bool { !provider.needsBaseURL || effectiveBaseURL != nil }

    /// Ready to ask, given whether a key is stored for this provider.
    public func isReady(hasKey: Bool) -> Bool {
        hasEndpoint && (!provider.needsKey || hasKey || isLocal)
    }

    /// Environment for the engine. The key is passed only here, in-process, from the Keychain.
    public func environment(apiKey: String?) -> [String: String] {
        var env = ["PGBOT_AI_PROVIDER": provider.engineName]
        if let k = apiKey, !k.isEmpty { env["PGBOT_AI_API_KEY"] = k }
        if let m = effectiveModel { env["PGBOT_AI_MODEL"] = m }
        if let b = effectiveBaseURL { env["PGBOT_AI_BASE_URL"] = b }
        return env
    }
}

/// `pgbot ai check --json` (ai_check_schema_version 1.x). Additive keys ignored.
public struct AICheckResult: Codable, Sendable, Equatable {
    public struct Failure: Codable, Sendable, Equatable {
        /// config, auth, model, quota, network, provider
        public var kind: String
        public var message: String
        public init(kind: String, message: String) { self.kind = kind; self.message = message }
    }
    public var ok: Bool
    public var provider: String?
    public var model: String?
    public var host: String?
    public var local: Bool
    public var latencyMS: Int
    public var note: String?
    public var error: Failure?

    enum CodingKeys: String, CodingKey {
        case ok, provider, model, host, local, note, error
        case latencyMS = "latency_ms"
    }

    public init(ok: Bool, provider: String? = nil, model: String? = nil, host: String? = nil, local: Bool = false,
                latencyMS: Int = 0, note: String? = nil, error: Failure? = nil) {
        self.ok = ok; self.provider = provider; self.model = model; self.host = host; self.local = local
        self.latencyMS = latencyMS; self.note = note; self.error = error
    }

    /// One line for the form.
    public var summary: String {
        if ok { return "Works: \(model ?? "model") answered in \(latencyMS) ms." }
        switch error?.kind {
        case "auth": return "The provider rejected this key. Check it was copied in full and is still active."
        case "model": return "The key works, but this model isn't available to it. Pick another model."
        case "quota": return "The key works, but the account is out of credit or rate-limited."
        case "network": return "Couldn't reach \(host ?? "the provider"). Check the endpoint and your connection."
        case "config": return error?.message ?? "AI isn't fully configured."
        default: return error?.message ?? "The provider returned an error."
        }
    }

    /// The key itself was accepted (a later model or quota problem isn't the key's fault).
    public var keyAccepted: Bool { ok || error?.kind == "model" || error?.kind == "quota" }
}
