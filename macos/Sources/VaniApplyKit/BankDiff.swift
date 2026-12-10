import Foundation

/// Structured diff between the current answer bank and a validated incoming bank.
/// Holds only counts and keys (never answer values), with non-sensitive key lists
/// filtered to `.standard` answers so self-identification and secret data never surface.
public struct BankDiff: Equatable, Sendable {
    public let addedKeys: [String]
    public let updatedKeys: [String]
    public let unchangedKeys: [String]
    public let removedKeys: [String]

    /// Sorted keys of `.standard` answers only (never `.selfID` or `.secret`).
    public let nonSensitiveAddedKeys: [String]
    public let nonSensitiveUpdatedKeys: [String]
    public let nonSensitiveRemovedKeys: [String]

    public let settingsChanged: Bool

    public var added: Int { addedKeys.count }
    public var updated: Int { updatedKeys.count }
    public var unchanged: Int { unchangedKeys.count }
    public var removed: Int { removedKeys.count }
    public var currentTotal: Int { updated + unchanged + removed }
    public var incomingTotal: Int { added + updated + unchanged }
    public var hasChanges: Bool { added > 0 || updated > 0 || removed > 0 || settingsChanged }

    public init(
        addedKeys: [String],
        updatedKeys: [String],
        unchangedKeys: [String],
        removedKeys: [String],
        nonSensitiveAddedKeys: [String],
        nonSensitiveUpdatedKeys: [String],
        nonSensitiveRemovedKeys: [String],
        settingsChanged: Bool
    ) {
        self.addedKeys = addedKeys
        self.updatedKeys = updatedKeys
        self.unchangedKeys = unchangedKeys
        self.removedKeys = removedKeys
        self.nonSensitiveAddedKeys = nonSensitiveAddedKeys
        self.nonSensitiveUpdatedKeys = nonSensitiveUpdatedKeys
        self.nonSensitiveRemovedKeys = nonSensitiveRemovedKeys
        self.settingsChanged = settingsChanged
    }

    /// Compare `current` against a validated `incoming` bank.
    public static func compare(current: Bank, incoming: Bank) -> BankDiff {
        var addedKeys: [String] = []
        var updatedKeys: [String] = []
        var unchangedKeys: [String] = []
        var removedKeys: [String] = []

        var nonSensitiveAddedKeys: [String] = []
        var nonSensitiveUpdatedKeys: [String] = []
        var nonSensitiveRemovedKeys: [String] = []

        for key in incoming.answers.keys.sorted() {
            guard let next = incoming.answers[key] else { continue }
            if let existing = current.answers[key] {
                if existing == next {
                    unchangedKeys.append(key)
                } else {
                    updatedKeys.append(key)
                    if existing.sensitivity == .standard && next.sensitivity == .standard {
                        nonSensitiveUpdatedKeys.append(key)
                    }
                }
            } else {
                addedKeys.append(key)
                if next.sensitivity == .standard {
                    nonSensitiveAddedKeys.append(key)
                }
            }
        }

        for key in current.answers.keys.sorted() {
            guard let existing = current.answers[key] else { continue }
            if incoming.answers[key] == nil {
                removedKeys.append(key)
                if existing.sensitivity == .standard {
                    nonSensitiveRemovedKeys.append(key)
                }
            }
        }

        return BankDiff(
            addedKeys: addedKeys,
            updatedKeys: updatedKeys,
            unchangedKeys: unchangedKeys,
            removedKeys: removedKeys,
            nonSensitiveAddedKeys: nonSensitiveAddedKeys,
            nonSensitiveUpdatedKeys: nonSensitiveUpdatedKeys,
            nonSensitiveRemovedKeys: nonSensitiveRemovedKeys,
            settingsChanged: current.settings != incoming.settings
        )
    }
}
