import SwiftCompilerPlugin
import SwiftSyntax
import SwiftSyntaxMacros

/// `scripts/e2e.sh` changes this value in each worktree.
let localMacroValue = "original"

public struct LocalMacroValueMacro: ExpressionMacro {
  public static func expansion(
    of node: some FreestandingMacroExpansionSyntax,
    in context: some MacroExpansionContext
  ) throws -> ExprSyntax {
    "\(literal: localMacroValue)"
  }
}

@main
struct LocalMacrosPlugin: CompilerPlugin {
  let providingMacros: [Macro.Type] = [LocalMacroValueMacro.self]
}
