namespace Billing;

public static class MoneyExtensions
{
    public static decimal WithTax(this Invoice invoice, decimal rate) => invoice.Amount * (1 + rate);

    public static T FirstOr<T>(IEnumerable<T> items, T fallback) => items.DefaultIfEmpty(fallback).First();
}
