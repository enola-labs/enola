// Two endpoint types in one file, each with its own extension: each type's path is
// paired with its own method, and both yield client routes.
enum AccountEndpoint: APIEndpoint {
    case profile
    case delete
}

extension AccountEndpoint {
    var urlPathComponent: String {
        switch self {
        case .profile: return "account"
        case .delete: return "account"
        }
    }
    var method: HTTPMethod {
        switch self {
        case .profile: return .get
        case .delete: return .post
        }
    }
}

enum SessionEndpoint: APIEndpoint {
    case refresh
}

extension SessionEndpoint {
    var method: HTTPMethod {
        switch self {
        case .refresh: return .post
        }
    }
    var urlPathComponent: String {
        switch self {
        case .refresh: return "session/refresh"
        }
    }
}
