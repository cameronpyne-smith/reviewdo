namespace Billing;

public interface IInvoiceStore
{
    /// <summary>Stores an invoice.</summary>
    void Save(Invoice invoice);

    Invoice? Find(string id);

    int Count { get; }

    string Describe() => $"{Count} invoices";
}
