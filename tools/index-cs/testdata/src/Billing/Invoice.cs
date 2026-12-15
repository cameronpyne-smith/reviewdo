namespace Billing;

/// <summary>An invoice line total.</summary>
/// <param name="Id">Invoice number.</param>
[Serializable]
public record Invoice(string Id, decimal Amount)
{
    public InvoiceStatus Status { get; init; } = InvoiceStatus.Draft;

    public string Customer { get; set; } = "";

    public Invoice Paid() => this with { Status = InvoiceStatus.Paid };
}

public enum InvoiceStatus
{
    Draft,
    Sent,
    Paid,
}
