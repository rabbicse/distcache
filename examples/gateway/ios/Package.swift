// swift-tools-version:5.9
// GatewayClient: a small URLSession client for distcache-gateway, for iOS
// and macOS apps. GatewayDemo is a command-line demo of it (macOS).
import PackageDescription

let package = Package(
    name: "GatewayDemo",
    platforms: [.iOS(.v16), .macOS(.v13)],
    products: [
        .library(name: "GatewayClient", targets: ["GatewayClient"]),
        .executable(name: "gateway-demo", targets: ["GatewayDemo"]),
    ],
    targets: [
        .target(name: "GatewayClient"),
        .executableTarget(name: "GatewayDemo", dependencies: ["GatewayClient"]),
        .testTarget(name: "GatewayClientTests", dependencies: ["GatewayClient"]),
    ]
)
