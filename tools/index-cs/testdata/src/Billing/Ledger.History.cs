namespace Billing;

public partial class Ledger
{
    public List<Invoice> History { get; } = new();

    public void Record(Invoice invoice)
    {
        History.Add(invoice);
        Add(invoice);
    }
}
