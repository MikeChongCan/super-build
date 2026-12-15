import CasePaths
import SwiftUI

@CasePathable
enum Screen {
  case home
  case detail(id: Int)
}

@main
struct RemoteMacroApp: App {
  private static let message = "RemoteMacroApp value=\(Screen.detail(id: 42)[case: \.detail] ?? 0)"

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
