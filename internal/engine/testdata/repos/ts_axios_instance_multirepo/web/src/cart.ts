import axios from "axios";

// An instance created and used in one file, with a path relative to its base.
const cart = axios.create({ baseURL: "/api/v1" });
export const getCart = () => cart.get("cart");

// A base known only at run time is no prefix: this stays /session, unresolved.
const auth = axios.create({ baseURL: import.meta.env.VITE_AUTH_URL });
export const session = () => auth.get("/session");
