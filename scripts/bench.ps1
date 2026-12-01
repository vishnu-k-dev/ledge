# Runs every k6 scenario against a fresh compose stack; summaries land in benchmarks/results/.
$root = (Resolve-Path "$PSScriptRoot\..").Path
Set-Location $root
docker compose down -v *> $null
docker compose up --build -d
for ($i = 0; $i -lt 60; $i++) { try { Invoke-RestMethod http://localhost:8080/health -TimeoutSec 2 | Out-Null; break } catch { Start-Sleep 2 } }
New-Item -ItemType Directory -Force "$root\benchmarks\results" | Out-Null
foreach ($s in 'mixed', 'burst', 'deposits_withdrawals', 'transfers', 'idempotency_storm') {
    docker run --rm -i --network ledge_default -v "$root\benchmarks:/b" -e BASE_URL=http://app:8080 grafana/k6 run `
        --quiet --summary-trend-stats "avg,med,p(95),p(99),max" --summary-export "/b/results/$s.json" "/b/k6/$s.js" *> "$root\benchmarks\results\$s.log"
    "$s exit=$LASTEXITCODE"
}
