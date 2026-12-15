using App;

var checkout = new Checkout(new MemoryInvoiceStore());
var paid = checkout.Pay("A-1", 100m);
Console.WriteLine(paid.Status == InvoiceStatus.Paid ? "ok" : Missing.Thing());
