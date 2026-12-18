// A versioned API: every route lives under /api/v1 or /api/v2.
const app = require('express')();

app.get('/api/v1/products', listProducts);
app.get('/api/v1/products/:id', getProduct);
app.get('/api/v1/cart', getCart);
app.post('/api/v2/orders', createOrder);

module.exports = app;
