import Foundation

/// Prices as a person reads them, US dollars per million tokens, and as vani keeps them,
/// nano-USD per token ($1 per million tokens is 1000).
public enum ModelPrice {
    /// vani's config.MaxNanoUSDPerToken.
    static let maxNanoUSD: Int64 = 1_000_000

    /// "4", "0.25" or "$4.00" as nano-USD per token. Nil for text that is not a price vani can
    /// hold; rounded up, so a price is never understated.
    public static func nanoUSD(dollarsPerMillion text: String) -> Int64? {
        var t = text.trimmingCharacters(in: .whitespacesAndNewlines)
        if t.hasPrefix("$") { t.removeFirst() }
        // Decimal(string:) reads "1.2.3" as 1.2, so a second point is refused here.
        guard !t.isEmpty, t.allSatisfy({ $0.isASCII && ($0.isNumber || $0 == ".") }), t.count(where: { $0 == "." }) <= 1,
              let dollars = Decimal(string: t, locale: Locale(identifier: "en_US_POSIX")) else { return nil }
        var scaled = dollars * 1000, rounded = Decimal()
        NSDecimalRound(&rounded, &scaled, 0, .up)
        guard rounded > 0, rounded <= Decimal(maxNanoUSD) else { return nil }
        return NSDecimalNumber(decimal: rounded).int64Value
    }

    /// 4000 as "4"; empty when no price is known.
    public static func dollarsPerMillion(_ nanoUSD: Int64) -> String {
        guard nanoUSD > 0 else { return "" }
        return NSDecimalNumber(decimal: Decimal(nanoUSD) / 1000).description(withLocale: Locale(identifier: "en_US_POSIX"))
    }

    /// "$4 in, $20 out per 1M tokens", or nil when either price is unknown.
    public static func summary(input: Int64, output: Int64) -> String? {
        guard input > 0, output > 0 else { return nil }
        return "$\(dollarsPerMillion(input)) in, $\(dollarsPerMillion(output)) out per 1M tokens"
    }
}
