// swift-tools-version: 6.0
import CompilerPluginSupport
import PackageDescription

let package = Package(
  name: "LocalMacros",
  platforms: [.macOS(.v14)],
  products: [.library(name: "LocalMacros", targets: ["LocalMacros"])],
  dependencies: [
    .package(url: "https://github.com/swiftlang/swift-syntax", exact: "603.0.2")
  ],
  targets: [
    .macro(
      name: "LocalMacrosPlugin",
      dependencies: [
        .product(name: "SwiftCompilerPlugin", package: "swift-syntax"),
        .product(name: "SwiftSyntaxMacros", package: "swift-syntax"),
      ]
    ),
    .target(name: "LocalMacros", dependencies: ["LocalMacrosPlugin"]),
  ]
)
