import axios from "axios";

// The shared instance every module imports by name. axios joins this base and each
// call's path, so the routes below are under /api/v1, not at the path a call passes.
export const http = axios.create({ baseURL: "/api/v1" });
