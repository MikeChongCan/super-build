import LocalMacros
import SwiftUI

@main
struct LocalMacroApp: App {
  // The text comes from the macro implementation in LocalMacros/Sources/LocalMacrosPlugin.
  private static let message = "LocalMacroApp value=\(#localMacroValue)"

  init() {
    // Lets a script check the built app without a window.
    if CommandLine.arguments.contains("--print") {
      print(Self.message)
      exit(0)
    }
  }

  var body: some Scene {
    WindowGroup {
      Text(Self.message).padding()
    }
  }
}
