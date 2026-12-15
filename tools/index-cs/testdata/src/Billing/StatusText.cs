namespace Billing;

public static class StatusText
{
    public static string Label(InvoiceStatus status)
    {
        switch (status)
        {
            case InvoiceStatus.Draft:
                return "draft";
            default:
                return "other";
        }
    }

    public static bool IsOpen(InvoiceStatus? status) => status switch
    {
        InvoiceStatus.Paid => false,
        null => false,
        _ => true,
    };

    public static bool IsFinal(Invoice invoice) => invoice.Status is InvoiceStatus.Paid;
}
