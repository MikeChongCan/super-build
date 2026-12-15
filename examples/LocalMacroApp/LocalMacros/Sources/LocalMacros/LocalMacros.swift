/// Expands to the string that the macro implementation holds.
@freestanding(expression)
public macro localMacroValue() -> String =
  #externalMacro(module: "LocalMacrosPlugin", type: "LocalMacroValueMacro")
