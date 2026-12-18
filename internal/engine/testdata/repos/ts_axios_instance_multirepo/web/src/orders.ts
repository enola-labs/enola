import api from "./orders-http";

// The base ends in a slash and the path starts with one: axios sends /api/v2/orders.
export const createOrder = (body: unknown) => api.post("/orders", body);
