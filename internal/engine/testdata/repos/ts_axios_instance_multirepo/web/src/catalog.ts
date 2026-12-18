import { http } from "./http";

// Through the imported instance: /api/v1/products and /api/v1/products/{}. The first
// has one segment of its own, which matched no server route while the base was lost.
export const listProducts = () => http.get("/products");
export const getProduct = (id: string) => http.get(`/products/${id}`);
