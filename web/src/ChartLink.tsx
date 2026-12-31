import { chartSearchUrl, type Market } from './api'

// Symbol that opens a Google search for the stock (with its chart) in a new tab.
export default function ChartLink({ item }: { item: { id: string; market: Market; kind: string; symbol: string; name: string } }) {
  return (
    <a
      className="sym chart-link"
      href={chartSearchUrl(item)}
      target="_blank"
      rel="noopener noreferrer"
      title={`Open ${item.symbol} chart on Google`}
      aria-label={`${item.symbol} chart on Google (opens in a new tab)`}
    >
      {item.symbol}
      <span className="ext" aria-hidden="true">
        ↗
      </span>
    </a>
  )
}
