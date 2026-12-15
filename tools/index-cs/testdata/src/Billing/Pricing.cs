namespace Billing;

public abstract class PriceRule
{
    public abstract decimal Apply(decimal amount);

    public virtual string Describe()
    {
        return GetType().Name;
    }
}

public class DiscountRule : PriceRule
{
    public decimal Percent { get; set; }

    public override decimal Apply(decimal amount) => amount - amount * Percent / 100m;

    public override string Describe() => base.Describe() + " " + Percent;
}
