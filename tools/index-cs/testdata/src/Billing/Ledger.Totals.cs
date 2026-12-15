namespace Billing;

public partial class Ledger
{
    public decimal Total { get; private set; }

    public void Add(Invoice invoice) => Total += invoice.Amount;
}
