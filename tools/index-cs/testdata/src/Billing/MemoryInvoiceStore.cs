namespace Billing;

public class MemoryInvoiceStore : IInvoiceStore
{
    private readonly Dictionary<string, Invoice> items = new();
    private int writes;

    public int Count => items.Count;

    public void Save(Invoice invoice)
    {
        items[invoice.Id] = invoice;
        writes++;
    }

    public Invoice? Find(string id) => items.TryGetValue(id, out var found) ? found : null;
}
