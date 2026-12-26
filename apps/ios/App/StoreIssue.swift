import Foundation

struct StoreIssue: LocalizedError {
    let message: String
    let diagnostic: String?
    let requiresAccountAction: Bool
    var errorDescription: String? { message }
}

enum StoreIssuePresentation {
    static func message(_ message: String, diagnostic: String?, includingDiagnostic: Bool = true) -> String {
        guard includingDiagnostic, let diagnostic else { return message }
        let detail = diagnostic.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !detail.isEmpty else { return message }
        return message + "\n诊断：" + detail
    }
}

/// Append-only diagnostic log in Documents/IPADecrypt.log, visible in the
/// Files app (UIFileSharingEnabled) for export. Never records passwords,
/// tokens, or full email addresses.
enum AppLog {
    private static let queue = DispatchQueue(label: "local.ipalab.applog")
    private static var fileURL: URL {
        FileManager.default.urls(for: .documentDirectory, in: .userDomainMask)[0]
            .appendingPathComponent("IPADecrypt.log")
    }

    static func write(_ operation: String, _ detail: String = "") {
        let stamp = ISO8601DateFormatter().string(from: Date())
        let line = stamp + " [" + operation + "] " + sanitize(detail) + "\n"
        queue.async {
            let url = fileURL
            if let size = try? FileManager.default.attributesOfItem(atPath: url.path)[.size] as? Int,
               size > 2_000_000 {
                try? FileManager.default.removeItem(at: url)
            }
            if let handle = try? FileHandle(forWritingTo: url) {
                defer { try? handle.close() }
                _ = try? handle.seekToEnd()
                try? handle.write(contentsOf: Data(line.utf8))
            } else {
                try? Data(line.utf8).write(to: url, options: [.atomic])
            }
        }
    }

    static func maskedEmail(_ email: String) -> String {
        guard let at = email.firstIndex(of: "@") else { return "[account]" }
        let head = email[..<at].prefix(2)
        return head + "***" + email[at...]
    }

    private static func sanitize(_ text: String) -> String {
        var result = text
        let patterns = [
            "[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\\.[A-Za-z]{2,}",
            "https?://\\S+",
            "[A-Za-z0-9+/=_-]{32,}",
        ]
        for pattern in patterns {
            result = result.replacingOccurrences(of: pattern, with: "[redacted]",
                                                 options: .regularExpression)
        }
        return result.replacingOccurrences(of: "\n", with: " | ")
    }
}
