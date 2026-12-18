import Foundation

enum HTTPMethod {
    case get
    case post
}

// APIEndpoint is a Moya/TargetType-style endpoint protocol. Its protocol-extension
// default `urlPrefixComponent` supplies the repo-wide version prefix "v2"
// (cache.go v70: default-prefix resolution), and a conforming endpoint enum is
// recognised as an HTTP client (cache.go v69: Swift endpoint-enum client).
protocol APIEndpoint {
    var urlPrefixComponent: String { get }
    var urlPathComponent: String { get }
    var method: HTTPMethod { get }
}

extension APIEndpoint {
    var urlPrefixComponent: String {
        "v2" // repo-wide default prefix for all endpoints
    }
}
