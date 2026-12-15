namespace Billing;

public sealed class FileInvoiceStore(string folder) : IInvoiceStore
{
    public string Folder { get; } = folder;

    void IInvoiceStore.Save(Invoice invoice) => File.WriteAllText(Path.Combine(Folder, invoice.Id), invoice.Amount.ToString());

    Invoice? IInvoiceStore.Find(string id) => null;

    int IInvoiceStore.Count => Directory.GetFiles(Folder).Length;
}
