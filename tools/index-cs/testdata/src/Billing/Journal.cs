namespace Billing;

public interface IFlushable
{
    void Flush();
}

public class FlushBase
{
    public void Flush() { }
}

public class Journal : FlushBase, IFlushable
{
    public class Entry
    {
        public string Text { get; set; } = "";
    }
}
