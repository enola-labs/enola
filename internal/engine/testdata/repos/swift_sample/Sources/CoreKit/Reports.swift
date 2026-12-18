// The endpoint example of docs/extraction/swift.md, verbatim: both switches are
// written on one line, `;` between their clauses. ReportsEndpoint declares no
// urlPrefixComponent of its own, so it inherits the protocol-extension default in
// Endpoints.swift where the default-prefix scan runs.
enum ReportsEndpoint: APIEndpoint {              // declares no prefix of its own
    case list
    case send([String: Any])
}

extension ReportsEndpoint {
    var urlPathComponent: String {
        switch self { case .list: return "reports.json"; case .send: return "reports.json" }
    }
    var method: HTTPMethod {
        switch self { case .list: return .get; case .send: return .post }
    }
}
