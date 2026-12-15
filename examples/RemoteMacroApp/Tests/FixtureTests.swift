import Foundation
import Testing

/// Finds a test file next to this source file, as snapshot tests do.
/// `#filePath` is a real path only when super-build runs with `prefix_mapping = false`.
@Test func readsFixtureNextToSourceFile() throws {
  let fixture = URL(filePath: #filePath)
    .deletingLastPathComponent()
    .appending(path: "Fixtures/greeting.txt")
  let text = try String(contentsOf: fixture, encoding: .utf8)
  #expect(text == "hello\n")
}
