namespace App;

public class Checkout
{
    private readonly IInvoiceStore store;
    private readonly Ledger ledger = new();

    public Checkout(IInvoiceStore store)
    {
        this.store = store;
    }

    public Invoice Pay(string id, decimal amount)
    {
        var invoice = new Invoice(id, amount) { Customer = "walk-in" };
        store.Save(invoice);
        ledger.Record(invoice);
        PriceRule rule = new DiscountRule { Percent = 10 };
        var net = rule.Apply(invoice.WithTax(0.2m));
        var label = StatusText.Label(invoice.Status);
        var first = MoneyExtensions.FirstOr(new[] { net }, 0m);
        Journal.Entry entry = new() { Text = label + first };
        Console.WriteLine(entry.Text + nameof(Ledger.Total));
        var finals = new[] { invoice }.Count(StatusText.IsFinal);
        return invoice.Paid();
    }
}
