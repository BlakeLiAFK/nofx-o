package trader

import (
	"encoding/json"
	"fmt"
	"log"
	"nofx/decision"
	"nofx/logger"
	"nofx/market"
	"nofx/mcp"
	"nofx/pool"
	"os"
	"strings"
	"time"
)

// AutoTraderConfig 自动交易配置（简化版 - AI全权决策）
type AutoTraderConfig struct {
	// Trader标识
	ID      string // Trader唯一标识（用于日志目录等）
	Name    string // Trader显示名称
	AIModel string // AI模型: "qwen" 或 "deepseek"

	// 交易模式
	PaperTrading bool // true=模拟交易, false=真实交易
	DryRun       bool // true=连接真实API但不下单(仅日志), false=真实交易

	// 交易平台选择
	Exchange string // "binance", "okx", "hyperliquid" 或 "aster"

	// 币安API配置
	BinanceAPIKey    string
	BinanceSecretKey string

	// OKX配置
	OKXAPIKey     string
	OKXSecretKey  string
	OKXPassphrase string

	// Hyperliquid配置
	HyperliquidPrivateKey string
	HyperliquidWalletAddr string
	HyperliquidTestnet    bool

	// Aster配置
	AsterUser       string // Aster主钱包地址
	AsterSigner     string // Aster API钱包地址
	AsterPrivateKey string // Aster API钱包私钥

	CoinPoolAPIURL string

	// AI配置
	UseQwen     bool
	DeepSeekKey string
	QwenKey     string

	// 自定义AI API配置
	CustomAPIURL    string
	CustomAPIKey    string
	CustomModelName string

	// 扫描配置
	ScanInterval time.Duration // 扫描间隔（建议3分钟）

	// 账户配置
	InitialBalance float64 // 初始金额（用于计算盈亏，需手动设置）

	// 杠杆配置
	BTCETHLeverage  int // BTC和ETH的杠杆倍数
	AltcoinLeverage int // 山寨币的杠杆倍数

	// 风险控制（仅作为提示，AI可自主决定）
	MaxDailyLoss    float64       // 最大日亏损百分比（提示）
	MaxDrawdown     float64       // 最大回撤百分比（提示）
	StopTradingTime time.Duration // 触发风控后暂停时长

	// 黑名单：AI不会对这些币种进行交易决策
	ExcludedSymbols []string

	// 流动性过滤：持仓价值低于此阈值的币种将被过滤（单位：百万美元，默认15M）
	MinOIValueMillions float64

	// 持仓数量限制：最多同时持有的币种数量（默认3个）
	MaxPositions int
}

// AutoTrader 自动交易器
type AutoTrader struct {
	id                    string // Trader唯一标识
	name                  string // Trader显示名称
	aiModel               string // AI模型名称
	exchange              string // 交易平台名称
	config                AutoTraderConfig
	trader                Trader // 使用Trader接口（支持多平台）
	mcpClient             *mcp.Client
	decisionLogger        *logger.DecisionLogger // 决策日志记录器
	initialBalance        float64
	dailyPnL              float64
	lastResetTime         time.Time
	stopUntil             time.Time
	isRunning             bool
	startTime             time.Time        // 系统启动时间
	callCount             int              // AI调用次数
	positionFirstSeenTime map[string]int64 // 持仓首次出现时间 (symbol_side -> timestamp毫秒)
	excludedSymbolsMap    map[string]bool  // 黑名单币种映射（快速查找）
}

// NewAutoTrader 创建自动交易器
func NewAutoTrader(config AutoTraderConfig) (*AutoTrader, error) {
	// 设置默认值
	if config.ID == "" {
		config.ID = "default_trader"
	}
	if config.Name == "" {
		config.Name = "Default Trader"
	}
	if config.AIModel == "" {
		if config.UseQwen {
			config.AIModel = "qwen"
		} else {
			config.AIModel = "deepseek"
		}
	}

	mcpClient := mcp.New()

	// 初始化AI
	if config.AIModel == "custom" {
		// 使用自定义API
		mcpClient.SetCustomAPI(config.CustomAPIURL, config.CustomAPIKey, config.CustomModelName)
		log.Printf("🤖 [%s] 使用自定义AI API: %s (模型: %s)", config.Name, config.CustomAPIURL, config.CustomModelName)
	} else if config.UseQwen || config.AIModel == "qwen" {
		// 使用Qwen
		mcpClient.SetQwenAPIKey(config.QwenKey, "")
		log.Printf("🤖 [%s] 使用阿里云Qwen AI", config.Name)
	} else {
		// 默认使用DeepSeek
		mcpClient.SetDeepSeekAPIKey(config.DeepSeekKey)
		log.Printf("🤖 [%s] 使用DeepSeek AI", config.Name)
	}

	// 初始化币种池API
	if config.CoinPoolAPIURL != "" {
		pool.SetCoinPoolAPI(config.CoinPoolAPIURL)
	}

	// 设置默认交易平台
	if config.Exchange == "" {
		config.Exchange = "binance"
	}

	// 根据配置创建对应的交易器
	var trader Trader

	// 如果启用了模拟交易模式
	if config.PaperTrading {
		log.Printf("🎮 [%s] 使用模拟交易器 (Paper Trading) - 无需API Key", config.Name)
		trader = NewMockTrader(config.Exchange, config.InitialBalance)
	} else {
		// 真实交易模式
		switch config.Exchange {
		case "binance":
			log.Printf("🏦 [%s] 使用币安合约交易", config.Name)
			trader = NewFuturesTrader(config.BinanceAPIKey, config.BinanceSecretKey)
		case "hyperliquid":
			return nil, fmt.Errorf("Hyperliquid交易所需要Go 1.25+版本支持，当前版本不支持。请使用binance、okx或paper_trading模式")
		case "aster":
			return nil, fmt.Errorf("Aster交易所需要特定依赖，当前版本不支持。请使用binance、okx或paper_trading模式")
		case "okx":
			log.Printf("🏦 [%s] 使用OKX交易", config.Name)
			trader = NewOKXTrader(config.OKXAPIKey, config.OKXSecretKey, config.OKXPassphrase, config.DryRun)
		default:
			return nil, fmt.Errorf("不支持的交易平台: %s", config.Exchange)
		}
	}

	// 验证初始金额配置
	if config.InitialBalance <= 0 {
		return nil, fmt.Errorf("初始金额必须大于0，请在配置中设置InitialBalance")
	}

	// 初始化决策日志记录器（使用trader ID创建独立目录）
	logDir := fmt.Sprintf("decision_logs/%s", config.ID)
	decisionLogger := logger.NewDecisionLogger(logDir)

	// 初始化黑名单映射
	excludedSymbolsMap := make(map[string]bool)
	for _, symbol := range config.ExcludedSymbols {
		// 统一转换为大写（支持两种格式：BTCUSDT 或 BTC-USDT-SWAP）
		normalizedSymbol := strings.ToUpper(symbol)
		excludedSymbolsMap[normalizedSymbol] = true

		// 如果是 Binance 格式，也添加 OKX 格式
		if !strings.Contains(normalizedSymbol, "-") {
			// BTCUSDT -> BTC-USDT-SWAP
			if strings.HasSuffix(normalizedSymbol, "USDT") {
				baseCurrency := strings.TrimSuffix(normalizedSymbol, "USDT")
				okxFormat := baseCurrency + "-USDT-SWAP"
				excludedSymbolsMap[okxFormat] = true
			}
		} else {
			// BTC-USDT-SWAP -> BTCUSDT, BTC-USDT (OKX持仓格式)
			if strings.Contains(normalizedSymbol, "-") && strings.HasSuffix(normalizedSymbol, "-SWAP") {
				parts := strings.Split(normalizedSymbol, "-")
				if len(parts) == 3 {
					// 添加 Binance 格式: BTCUSDT
					binanceFormat := parts[0] + parts[1]
					excludedSymbolsMap[binanceFormat] = true

					// 添加 OKX 持仓格式: BTC-USDT (OKX API返回的持仓格式)
					okxPosFormat := parts[0] + "-" + parts[1]
					excludedSymbolsMap[okxPosFormat] = true
				}
			}
		}
	}

	if len(config.ExcludedSymbols) > 0 {
		log.Printf("🚫 [%s] 已配置币种黑名单 (%d个): %v", config.Name, len(config.ExcludedSymbols), config.ExcludedSymbols)
	}

	return &AutoTrader{
		id:                    config.ID,
		name:                  config.Name,
		aiModel:               config.AIModel,
		exchange:              config.Exchange,
		config:                config,
		trader:                trader,
		mcpClient:             mcpClient,
		decisionLogger:        decisionLogger,
		initialBalance:        config.InitialBalance,
		lastResetTime:         time.Now(),
		startTime:             time.Now(),
		callCount:             0,
		isRunning:             false,
		positionFirstSeenTime: make(map[string]int64),
		excludedSymbolsMap:    excludedSymbolsMap,
	}, nil
}

// Run 运行自动交易主循环
func (at *AutoTrader) Run() error {
	at.isRunning = true
	log.Println("🚀 AI驱动自动交易系统启动")
	log.Printf("💰 初始余额: %.2f USDT", at.initialBalance)
	log.Printf("⚙️  扫描间隔: %v", at.config.ScanInterval)
	log.Println("🤖 AI将全权决定杠杆、仓位大小、止损止盈等参数")

	ticker := time.NewTicker(at.config.ScanInterval)
	defer ticker.Stop()

	// 首次立即执行
	if err := at.runCycle(); err != nil {
		log.Printf("❌ 执行失败: %v", err)
	}

	for at.isRunning {
		select {
		case <-ticker.C:
			if err := at.runCycle(); err != nil {
				log.Printf("❌ 执行失败: %v", err)
			}
		}
	}

	return nil
}

// Stop 停止自动交易
func (at *AutoTrader) Stop() {
	at.isRunning = false
	log.Println("⏹ 自动交易系统停止")
}

// runCycle 运行一个交易周期（使用AI全权决策）
func (at *AutoTrader) runCycle() error {
	at.callCount++

	log.Printf("\n" + strings.Repeat("=", 70))
	log.Printf("⏰ %s - AI决策周期 #%d", time.Now().Format("2006-01-02 15:04:05"), at.callCount)
	log.Printf(strings.Repeat("=", 70))

	// 创建决策记录
	record := &logger.DecisionRecord{
		ExecutionLog: []string{},
		Success:      true,
	}

	// 1. 检查是否需要停止交易
	if time.Now().Before(at.stopUntil) {
		remaining := at.stopUntil.Sub(time.Now())
		log.Printf("⏸ 风险控制：暂停交易中，剩余 %.0f 分钟", remaining.Minutes())
		record.Success = false
		record.ErrorMessage = fmt.Sprintf("风险控制暂停中，剩余 %.0f 分钟", remaining.Minutes())
		at.decisionLogger.LogDecision(record)
		return nil
	}

	// 2. 重置日盈亏（每天重置）
	if time.Since(at.lastResetTime) > 24*time.Hour {
		at.dailyPnL = 0
		at.lastResetTime = time.Now()
		log.Println("📅 日盈亏已重置")
	}

	// 3. 收集交易上下文
	ctx, err := at.buildTradingContext()
	if err != nil {
		record.Success = false
		record.ErrorMessage = fmt.Sprintf("构建交易上下文失败: %v", err)
		at.decisionLogger.LogDecision(record)
		return fmt.Errorf("构建交易上下文失败: %w", err)
	}

	// 保存账户状态快照
	record.AccountState = logger.AccountSnapshot{
		TotalBalance:          ctx.Account.TotalEquity,
		AvailableBalance:      ctx.Account.AvailableBalance,
		TotalUnrealizedProfit: ctx.Account.TotalPnL,
		PositionCount:         ctx.Account.PositionCount,
		MarginUsedPct:         ctx.Account.MarginUsedPct,
	}

	// 保存持仓快照
	for _, pos := range ctx.Positions {
		record.Positions = append(record.Positions, logger.PositionSnapshot{
			Symbol:           pos.Symbol,
			Side:             pos.Side,
			PositionAmt:      pos.Quantity,
			EntryPrice:       pos.EntryPrice,
			MarkPrice:        pos.MarkPrice,
			UnrealizedProfit: pos.UnrealizedPnL,
			Leverage:         float64(pos.Leverage),
			LiquidationPrice: pos.LiquidationPrice,
		})
	}

	// 保存候选币种列表
	for _, coin := range ctx.CandidateCoins {
		record.CandidateCoins = append(record.CandidateCoins, coin.Symbol)
	}

	log.Printf("📊 账户净值: %.2f USDT | 可用: %.2f USDT | 持仓: %d",
		ctx.Account.TotalEquity, ctx.Account.AvailableBalance, ctx.Account.PositionCount)

	// 输出持仓详情表格
	if len(ctx.Positions) > 0 {
		printPositionTable(ctx.Positions, ctx.Account.AvailableBalance)
	}

	// 🛡️ 4. 检查并调整保证金（OKX专用：防爆仓 + 优化资金效率）
	if okxTrader, ok := at.trader.(*OKXTrader); ok && len(ctx.Positions) > 0 {
		positions, err := at.trader.GetPositions()
		if err == nil {
			log.Println("🛡️  检查持仓保证金...")
			if err := okxTrader.CheckAndAdjustMargin(positions, ctx.Account.AvailableBalance); err != nil {
				log.Printf("⚠️  保证金检查失败: %v", err)
			}
		}
	}

	// 5. 调用AI获取完整决策
	log.Println("🤖 正在请求AI分析并决策...")
	decision, err := decision.GetFullDecision(ctx, at.mcpClient)

	// 即使有错误，也保存思维链、决策和输入prompt（用于debug）
	if decision != nil {
		record.InputPrompt = decision.UserPrompt
		record.CoTTrace = decision.CoTTrace
		if len(decision.Decisions) > 0 {
			decisionJSON, _ := json.MarshalIndent(decision.Decisions, "", "  ")
			record.DecisionJSON = string(decisionJSON)
		}
	}

	if err != nil {
		record.Success = false
		record.ErrorMessage = fmt.Sprintf("获取AI决策失败: %v", err)

		// 打印AI思维链（即使有错误）
		if decision != nil && decision.CoTTrace != "" {
			log.Printf("\n" + strings.Repeat("-", 70))
			log.Println("💭 AI思维链分析（错误情况）:")
			log.Println(strings.Repeat("-", 70))
			log.Println(decision.CoTTrace)
			log.Printf(strings.Repeat("-", 70) + "\n")
		}

		at.decisionLogger.LogDecision(record)
		return fmt.Errorf("获取AI决策失败: %w", err)
	}

	// 5. 打印AI思维链
	log.Printf("\n" + strings.Repeat("-", 70))
	log.Println("💭 AI思维链分析:")
	log.Println(strings.Repeat("-", 70))
	log.Println(decision.CoTTrace)
	log.Printf(strings.Repeat("-", 70) + "\n")

	// 6. 打印AI决策
	log.Printf("📋 AI决策列表 (%d 个):\n", len(decision.Decisions))
	for i, d := range decision.Decisions {
		log.Printf("  [%d] %s: %s - %s", i+1, d.Symbol, d.Action, d.Reasoning)
		if d.Action == "open_long" || d.Action == "open_short" {
			log.Printf("      杠杆: %dx | 仓位: %.2f USDT | 止损: %.4f | 止盈: %.4f",
				d.Leverage, d.PositionSizeUSD, d.StopLoss, d.TakeProfit)
		}
	}
	log.Println()

	// 7. 对决策排序：确保先平仓后开仓（防止仓位叠加超限）
	sortedDecisions := sortDecisionsByPriority(decision.Decisions)

	log.Println("🔄 执行顺序（已优化）: 先平仓→后开仓")
	for i, d := range sortedDecisions {
		log.Printf("  [%d] %s %s", i+1, d.Symbol, d.Action)
	}
	log.Println()

	// 执行决策并记录结果
	for _, d := range sortedDecisions {
		actionRecord := logger.DecisionAction{
			Action:    d.Action,
			Symbol:    d.Symbol,
			Quantity:  0,
			Leverage:  d.Leverage,
			Price:     0,
			Timestamp: time.Now(),
			Success:   false,
		}

		if err := at.executeDecisionWithRecord(&d, &actionRecord); err != nil {
			log.Printf("❌ 执行决策失败 (%s %s): %v", d.Symbol, d.Action, err)
			actionRecord.Error = err.Error()
			record.ExecutionLog = append(record.ExecutionLog, fmt.Sprintf("❌ %s %s 失败: %v", d.Symbol, d.Action, err))
		} else {
			actionRecord.Success = true
			record.ExecutionLog = append(record.ExecutionLog, fmt.Sprintf("✓ %s %s 成功", d.Symbol, d.Action))
			// 成功执行后短暂延迟
			time.Sleep(1 * time.Second)
		}

		record.Decisions = append(record.Decisions, actionRecord)
	}

	// 8. 保存决策记录
	if err := at.decisionLogger.LogDecision(record); err != nil {
		log.Printf("⚠ 保存决策记录失败: %v", err)
	}

	return nil
}

// buildTradingContext 构建交易上下文
func (at *AutoTrader) buildTradingContext() (*decision.Context, error) {
	// 1. 获取账户信息
	balance, err := at.trader.GetBalance()
	if err != nil {
		return nil, fmt.Errorf("获取账户余额失败: %w", err)
	}

	// 获取账户字段
	totalWalletBalance := 0.0
	totalUnrealizedProfit := 0.0
	availableBalance := 0.0

	if wallet, ok := balance["totalWalletBalance"].(float64); ok {
		totalWalletBalance = wallet
	}
	if unrealized, ok := balance["totalUnrealizedProfit"].(float64); ok {
		totalUnrealizedProfit = unrealized
	}
	if avail, ok := balance["availableBalance"].(float64); ok {
		availableBalance = avail
	}

	// Total Equity = 钱包余额 + 未实现盈亏
	totalEquity := totalWalletBalance + totalUnrealizedProfit

	// 2. 获取持仓信息
	positions, err := at.trader.GetPositions()
	if err != nil {
		return nil, fmt.Errorf("获取持仓失败: %w", err)
	}

	var positionInfos []decision.PositionInfo
	totalMarginUsed := 0.0

	// 当前持仓的key集合（用于清理已平仓的记录）
	currentPositionKeys := make(map[string]bool)

	for _, pos := range positions {
		// 安全的类型断言，避免 nil 值导致 panic
		symbol, ok := pos["symbol"].(string)
		if !ok || symbol == "" {
			log.Printf("警告: 持仓信息缺少有效的 symbol，跳过该持仓")
			continue
		}

		// 🚫 黑名单检查：跳过黑名单币种，不展示给 AI
		if at.excludedSymbolsMap[symbol] {
			log.Printf("🚫 跳过黑名单持仓: %s (该持仓不会出现在AI决策中)", symbol)
			continue
		}

		side, ok := pos["side"].(string)
		if !ok || side == "" {
			log.Printf("警告: 持仓 %s 缺少有效的 side，跳过该持仓", symbol)
			continue
		}

		entryPrice, ok := pos["entryPrice"].(float64)
		if !ok {
			log.Printf("警告: 持仓 %s %s 缺少有效的 entryPrice，跳过该持仓", symbol, side)
			continue
		}

		markPrice, ok := pos["markPrice"].(float64)
		if !ok {
			log.Printf("警告: 持仓 %s %s 缺少有效的 markPrice，跳过该持仓", symbol, side)
			continue
		}

		quantity, ok := pos["positionAmt"].(float64)
		if !ok {
			log.Printf("警告: 持仓 %s %s 缺少有效的 positionAmt，跳过该持仓", symbol, side)
			continue
		}
		if quantity < 0 {
			quantity = -quantity // 空仓数量为负，转为正数
		}

		unrealizedPnl, ok := pos["unRealizedProfit"].(float64)
		if !ok {
			unrealizedPnl = 0.0 // 使用默认值
		}

		liquidationPrice, ok := pos["liquidationPrice"].(float64)
		if !ok {
			liquidationPrice = 0.0 // 使用默认值
		}

		// 计算占用保证金（估算）
		leverage := 10 // 默认值，实际应该从持仓信息获取
		if lev, ok := pos["leverage"].(float64); ok {
			leverage = int(lev)
		}
		marginUsed := (quantity * markPrice) / float64(leverage)

		// 计算盈亏百分比（考虑杠杆）
		// 收益率 = 价格变化率 × 杠杆
		pnlPct := 0.0
		if side == "long" {
			pnlPct = ((markPrice - entryPrice) / entryPrice) * 100 * float64(leverage)
		} else {
			pnlPct = ((entryPrice - markPrice) / entryPrice) * 100 * float64(leverage)
		}
		totalMarginUsed += marginUsed

		// 跟踪持仓首次出现时间
		posKey := symbol + "_" + side
		currentPositionKeys[posKey] = true

		// 优先使用API返回的openTime（如果有的话）
		var updateTime int64
		if openTime, hasOpenTime := pos["openTime"].(int64); hasOpenTime && openTime > 0 {
			// API返回了开仓时间，直接使用
			updateTime = openTime
			// 同步到本地记录（用于其他交易所）
			at.positionFirstSeenTime[posKey] = openTime
		} else {
			// API没有返回开仓时间，使用本地记录
			if _, exists := at.positionFirstSeenTime[posKey]; !exists {
				// 新持仓，记录当前时间
				at.positionFirstSeenTime[posKey] = time.Now().UnixMilli()
			}
			updateTime = at.positionFirstSeenTime[posKey]
		}

		positionInfos = append(positionInfos, decision.PositionInfo{
			Symbol:           symbol,
			Side:             side,
			EntryPrice:       entryPrice,
			MarkPrice:        markPrice,
			Quantity:         quantity,
			Leverage:         leverage,
			UnrealizedPnL:    unrealizedPnl,
			UnrealizedPnLPct: pnlPct,
			LiquidationPrice: liquidationPrice,
			MarginUsed:       marginUsed,
			UpdateTime:       updateTime,
		})
	}

	// 清理已平仓的持仓记录（仅内存清理）
	for key := range at.positionFirstSeenTime {
		if !currentPositionKeys[key] {
			delete(at.positionFirstSeenTime, key)
		}
	}

	// 📊 显示当前持仓概况
	if len(positionInfos) > 0 {
		log.Printf("📊 当前持仓 %d 个:", len(positionInfos))
		for i, pos := range positionInfos {
			log.Printf("  %d. %s %s: 数量=%.4f, 入场=%.4f, 标记=%.4f, 盈亏=%.2f%%",
				i+1, pos.Symbol, pos.Side, pos.Quantity, pos.EntryPrice, pos.MarkPrice, pos.UnrealizedPnLPct)
		}
	} else {
		log.Printf("📊 当前无持仓")
	}

	// 3. 获取合并的候选币种池（AI500 + OI Top，去重）
	// 无论有没有持仓，都分析相同数量的币种（让AI看到所有好机会）
	// AI会根据保证金使用率和现有持仓情况，自己决定是否要换仓
	const ai500Limit = 20 // AI500取前20个评分最高的币种

	// 获取合并后的币种池（AI500 + OI Top）
	mergedPool, err := pool.GetMergedCoinPool(ai500Limit)
	if err != nil {
		return nil, fmt.Errorf("获取合并币种池失败: %w", err)
	}

	// 构建候选币种列表（包含来源信息，过滤黑名单）
	var candidateCoins []decision.CandidateCoin
	var excludedCount int
	for _, symbol := range mergedPool.AllSymbols {
		// 检查是否在黑名单中
		if at.excludedSymbolsMap[symbol] {
			excludedCount++
			continue
		}

		sources := mergedPool.SymbolSources[symbol]
		candidateCoins = append(candidateCoins, decision.CandidateCoin{
			Symbol:  symbol,
			Sources: sources, // "ai500" 和/或 "oi_top"
		})
	}

	debugMode := os.Getenv("DEBUG_MODE") == "true"

	if excludedCount > 0 {
		log.Printf("🚫 已过滤黑名单币种 %d 个", excludedCount)
	}
	log.Printf("📋 合并币种池: AI500前%d + OI_Top20 = 总计%d个候选币种 (黑名单后: %d个)",
		ai500Limit, len(mergedPool.AllSymbols), len(candidateCoins))

	// DEBUG模式：显示所有候选币种
	if debugMode {
		log.Printf("[DEBUG] 所有候选币种列表 (共%d个):", len(candidateCoins))
		for i, coin := range candidateCoins {
			log.Printf("[DEBUG]   %d. %s (来源: %v)", i+1, coin.Symbol, coin.Sources)
		}
	} else {
		// 显示前10个候选币种，帮助确认格式
		displayCount := len(candidateCoins)
		if displayCount > 10 {
			displayCount = 10
		}
		if displayCount > 0 {
			log.Printf("  候选币种示例 (前%d个):", displayCount)
			for i := 0; i < displayCount; i++ {
				log.Printf("    %d. %s (来源: %v)", i+1, candidateCoins[i].Symbol, candidateCoins[i].Sources)
			}
			if len(candidateCoins) > 10 {
				log.Printf("    ... 还有 %d 个币种", len(candidateCoins)-10)
			}
		}
	}

	// 4. 计算总盈亏
	totalPnL := totalEquity - at.initialBalance
	totalPnLPct := 0.0
	if at.initialBalance > 0 {
		totalPnLPct = (totalPnL / at.initialBalance) * 100
	}

	marginUsedPct := 0.0
	if totalEquity > 0 {
		marginUsedPct = (totalMarginUsed / totalEquity) * 100
	}

	// 5. 分析历史表现（最近100个周期，避免长期持仓的交易记录丢失）
	// 假设每3分钟一个周期，100个周期 = 5小时，足够覆盖大部分交易
	performance, err := at.decisionLogger.AnalyzePerformance(100)
	if err != nil {
		log.Printf("⚠️  分析历史表现失败: %v", err)
		// 不影响主流程，继续执行（但设置performance为nil以避免传递错误数据）
		performance = nil
	}

	// 6. 构建上下文
	ctx := &decision.Context{
		CurrentTime:        time.Now().Format("2006-01-02 15:04:05"),
		RuntimeMinutes:     int(time.Since(at.startTime).Minutes()),
		CallCount:          at.callCount,
		BTCETHLeverage:     at.config.BTCETHLeverage,     // 使用配置的杠杆倍数
		AltcoinLeverage:    at.config.AltcoinLeverage,    // 使用配置的杠杆倍数
		MinOIValueMillions: at.config.MinOIValueMillions, // 使用配置的持仓价值阈值
		MaxPositions:       at.config.MaxPositions,       // 使用配置的持仓数量限制
		Account: decision.AccountInfo{
			TotalEquity:      totalEquity,
			AvailableBalance: availableBalance,
			TotalPnL:         totalPnL,
			TotalPnLPct:      totalPnLPct,
			MarginUsed:       totalMarginUsed,
			MarginUsedPct:    marginUsedPct,
			PositionCount:    len(positionInfos),
		},
		Positions:      positionInfos,
		CandidateCoins: candidateCoins,
		Performance:    performance, // 添加历史表现分析
	}

	return ctx, nil
}

// executeDecisionWithRecord 执行AI决策并记录详细信息
func (at *AutoTrader) executeDecisionWithRecord(decision *decision.Decision, actionRecord *logger.DecisionAction) error {
	switch decision.Action {
	case "open_long":
		return at.executeOpenLongWithRecord(decision, actionRecord)
	case "open_short":
		return at.executeOpenShortWithRecord(decision, actionRecord)
	case "close_long":
		return at.executeCloseLongWithRecord(decision, actionRecord)
	case "close_short":
		return at.executeCloseShortWithRecord(decision, actionRecord)
	case "hold", "wait":
		// 无需执行，仅记录
		return nil
	default:
		return fmt.Errorf("未知的action: %s", decision.Action)
	}
}

// executeOpenLongWithRecord 执行开多仓并记录详细信息
func (at *AutoTrader) executeOpenLongWithRecord(decision *decision.Decision, actionRecord *logger.DecisionAction) error {
	log.Printf("  📈 开多仓: %s", decision.Symbol)

	// 🚫 黑名单检查：拒绝对黑名单币种进行交易
	if at.excludedSymbolsMap[decision.Symbol] {
		return fmt.Errorf("❌ %s 在黑名单中，拒绝开仓", decision.Symbol)
	}

	// ⚠️ 关键：检查是否已有同币种同方向持仓，如果有则拒绝开仓（防止仓位叠加超限）
	positions, err := at.trader.GetPositions()
	if err == nil {
		for _, pos := range positions {
			if pos["symbol"] == decision.Symbol && pos["side"] == "long" {
				return fmt.Errorf("❌ %s 已有多仓，拒绝开仓以防止仓位叠加超限。如需换仓，请先给出 close_long 决策", decision.Symbol)
			}
		}
	}

	// 💰 余额安全检查：确保不会用光所有余额
	balance, err := at.trader.GetBalance()
	if err != nil {
		return fmt.Errorf("获取账户余额失败: %w", err)
	}

	availableBalance := 0.0
	if avail, ok := balance["availableBalance"].(float64); ok {
		availableBalance = avail
	}

	// 防御性检查：确保杠杆大于0（应该在验证时已检查，但防止绕过）
	if decision.Leverage <= 0 {
		return fmt.Errorf("❌ 无效的杠杆倍数: %d（必须大于0）", decision.Leverage)
	}

	// 计算需要的保证金（仓位价值 / 杠杆）
	requiredMargin := decision.PositionSizeUSD / float64(decision.Leverage)

	// 检查：需要的保证金不能超过可用余额的80%（保留20%安全边际）
	maxAllowedMargin := availableBalance * 0.8
	if requiredMargin > maxAllowedMargin {
		return fmt.Errorf("❌ 余额不足：需要保证金 %.2f USDT，但只有 %.2f USDT 可用（最多使用80%% = %.2f USDT，需保留20%%安全边际）",
			requiredMargin, availableBalance, maxAllowedMargin)
	}

	// 检查：如果剩余余额太少（<10 USDT），也拒绝开仓
	remainingBalance := availableBalance - requiredMargin
	if remainingBalance < 10 {
		return fmt.Errorf("❌ 开仓后剩余余额过低（%.2f USDT < 10 USDT），为保障账户安全，拒绝开仓", remainingBalance)
	}

	log.Printf("  💰 余额检查通过: 可用=%.2f, 需要保证金=%.2f, 剩余=%.2f USDT",
		availableBalance, requiredMargin, remainingBalance)

	// 获取当前价格
	marketData, err := market.Get(decision.Symbol)
	if err != nil {
		return err
	}

	// 计算数量
	quantity := decision.PositionSizeUSD / marketData.CurrentPrice
	actionRecord.Quantity = quantity
	actionRecord.Price = marketData.CurrentPrice

	// 开仓
	order, err := at.trader.OpenLong(decision.Symbol, quantity, decision.Leverage)
	if err != nil {
		return err
	}

	// 记录订单ID
	if orderID, ok := order["orderId"].(int64); ok {
		actionRecord.OrderID = orderID
	}

	log.Printf("  ✓ 开仓成功，订单ID: %v, 数量: %.4f", order["orderId"], quantity)

	// 记录开仓时间（仅内存，下次API会返回真实时间）
	posKey := decision.Symbol + "_long"
	at.positionFirstSeenTime[posKey] = time.Now().UnixMilli()

	// 设置止损止盈
	if err := at.trader.SetStopLoss(decision.Symbol, "LONG", quantity, decision.StopLoss); err != nil {
		log.Printf("  ⚠ 设置止损失败: %v", err)
	}
	if err := at.trader.SetTakeProfit(decision.Symbol, "LONG", quantity, decision.TakeProfit); err != nil {
		log.Printf("  ⚠ 设置止盈失败: %v", err)
	}

	return nil
}

// executeOpenShortWithRecord 执行开空仓并记录详细信息
func (at *AutoTrader) executeOpenShortWithRecord(decision *decision.Decision, actionRecord *logger.DecisionAction) error {
	log.Printf("  📉 开空仓: %s", decision.Symbol)

	// 🚫 黑名单检查：拒绝对黑名单币种进行交易
	if at.excludedSymbolsMap[decision.Symbol] {
		return fmt.Errorf("❌ %s 在黑名单中，拒绝开仓", decision.Symbol)
	}

	// ⚠️ 关键：检查是否已有同币种同方向持仓，如果有则拒绝开仓（防止仓位叠加超限）
	positions, err := at.trader.GetPositions()
	if err == nil {
		for _, pos := range positions {
			if pos["symbol"] == decision.Symbol && pos["side"] == "short" {
				return fmt.Errorf("❌ %s 已有空仓，拒绝开仓以防止仓位叠加超限。如需换仓，请先给出 close_short 决策", decision.Symbol)
			}
		}
	}

	// 💰 余额安全检查：确保不会用光所有余额
	balance, err := at.trader.GetBalance()
	if err != nil {
		return fmt.Errorf("获取账户余额失败: %w", err)
	}

	availableBalance := 0.0
	if avail, ok := balance["availableBalance"].(float64); ok {
		availableBalance = avail
	}

	// 防御性检查：确保杠杆大于0（应该在验证时已检查，但防止绕过）
	if decision.Leverage <= 0 {
		return fmt.Errorf("❌ 无效的杠杆倍数: %d（必须大于0）", decision.Leverage)
	}

	// 计算需要的保证金（仓位价值 / 杠杆）
	requiredMargin := decision.PositionSizeUSD / float64(decision.Leverage)

	// 检查：需要的保证金不能超过可用余额的80%（保留20%安全边际）
	maxAllowedMargin := availableBalance * 0.8
	if requiredMargin > maxAllowedMargin {
		return fmt.Errorf("❌ 余额不足：需要保证金 %.2f USDT，但只有 %.2f USDT 可用（最多使用80%% = %.2f USDT，需保留20%%安全边际）",
			requiredMargin, availableBalance, maxAllowedMargin)
	}

	// 检查：如果剩余余额太少（<10 USDT），也拒绝开仓
	remainingBalance := availableBalance - requiredMargin
	if remainingBalance < 10 {
		return fmt.Errorf("❌ 开仓后剩余余额过低（%.2f USDT < 10 USDT），为保障账户安全，拒绝开仓", remainingBalance)
	}

	log.Printf("  💰 余额检查通过: 可用=%.2f, 需要保证金=%.2f, 剩余=%.2f USDT",
		availableBalance, requiredMargin, remainingBalance)

	// 获取当前价格
	marketData, err := market.Get(decision.Symbol)
	if err != nil {
		return err
	}

	// 计算数量
	quantity := decision.PositionSizeUSD / marketData.CurrentPrice
	actionRecord.Quantity = quantity
	actionRecord.Price = marketData.CurrentPrice

	// 开仓
	order, err := at.trader.OpenShort(decision.Symbol, quantity, decision.Leverage)
	if err != nil {
		return err
	}

	// 记录订单ID
	if orderID, ok := order["orderId"].(int64); ok {
		actionRecord.OrderID = orderID
	}

	log.Printf("  ✓ 开仓成功，订单ID: %v, 数量: %.4f", order["orderId"], quantity)

	// 记录开仓时间（仅内存，下次API会返回真实时间）
	posKey := decision.Symbol + "_short"
	at.positionFirstSeenTime[posKey] = time.Now().UnixMilli()

	// 设置止损止盈
	if err := at.trader.SetStopLoss(decision.Symbol, "SHORT", quantity, decision.StopLoss); err != nil {
		log.Printf("  ⚠ 设置止损失败: %v", err)
	}
	if err := at.trader.SetTakeProfit(decision.Symbol, "SHORT", quantity, decision.TakeProfit); err != nil {
		log.Printf("  ⚠ 设置止盈失败: %v", err)
	}

	return nil
}

// executeCloseLongWithRecord 执行平多仓并记录详细信息
func (at *AutoTrader) executeCloseLongWithRecord(decision *decision.Decision, actionRecord *logger.DecisionAction) error {
	log.Printf("  🔄 平多仓: %s", decision.Symbol)

	// 🚫 黑名单检查：拒绝对黑名单币种进行交易
	if at.excludedSymbolsMap[decision.Symbol] {
		return fmt.Errorf("❌ %s 在黑名单中，拒绝平仓", decision.Symbol)
	}

	// 获取当前价格
	marketData, err := market.Get(decision.Symbol)
	if err != nil {
		return err
	}
	actionRecord.Price = marketData.CurrentPrice

	// 平仓
	order, err := at.trader.CloseLong(decision.Symbol, 0) // 0 = 全部平仓
	if err != nil {
		return err
	}

	// 记录订单ID
	if orderID, ok := order["orderId"].(int64); ok {
		actionRecord.OrderID = orderID
	}

	log.Printf("  ✓ 平仓成功")
	return nil
}

// executeCloseShortWithRecord 执行平空仓并记录详细信息
func (at *AutoTrader) executeCloseShortWithRecord(decision *decision.Decision, actionRecord *logger.DecisionAction) error {
	log.Printf("  🔄 平空仓: %s", decision.Symbol)

	// 🚫 黑名单检查：拒绝对黑名单币种进行交易
	if at.excludedSymbolsMap[decision.Symbol] {
		return fmt.Errorf("❌ %s 在黑名单中，拒绝平仓", decision.Symbol)
	}

	// 获取当前价格
	marketData, err := market.Get(decision.Symbol)
	if err != nil {
		return err
	}
	actionRecord.Price = marketData.CurrentPrice

	// 平仓
	order, err := at.trader.CloseShort(decision.Symbol, 0) // 0 = 全部平仓
	if err != nil {
		return err
	}

	// 记录订单ID
	if orderID, ok := order["orderId"].(int64); ok {
		actionRecord.OrderID = orderID
	}

	log.Printf("  ✓ 平仓成功")
	return nil
}

// GetID 获取trader ID
func (at *AutoTrader) GetID() string {
	return at.id
}

// GetName 获取trader名称
func (at *AutoTrader) GetName() string {
	return at.name
}

// GetAIModel 获取AI模型
func (at *AutoTrader) GetAIModel() string {
	return at.aiModel
}

// GetDecisionLogger 获取决策日志记录器
func (at *AutoTrader) GetDecisionLogger() *logger.DecisionLogger {
	return at.decisionLogger
}

// GetStatus 获取系统状态（用于API）
func (at *AutoTrader) GetStatus() map[string]interface{} {
	aiProvider := "DeepSeek"
	if at.config.UseQwen {
		aiProvider = "Qwen"
	}

	return map[string]interface{}{
		"trader_id":       at.id,
		"trader_name":     at.name,
		"ai_model":        at.aiModel,
		"exchange":        at.exchange,
		"is_running":      at.isRunning,
		"start_time":      at.startTime.Format(time.RFC3339),
		"runtime_minutes": int(time.Since(at.startTime).Minutes()),
		"call_count":      at.callCount,
		"initial_balance": at.initialBalance,
		"scan_interval":   at.config.ScanInterval.String(),
		"stop_until":      at.stopUntil.Format(time.RFC3339),
		"last_reset_time": at.lastResetTime.Format(time.RFC3339),
		"ai_provider":     aiProvider,
	}
}

// GetAccountInfo 获取账户信息（用于API）
func (at *AutoTrader) GetAccountInfo() (map[string]interface{}, error) {
	balance, err := at.trader.GetBalance()
	if err != nil {
		return nil, fmt.Errorf("获取余额失败: %w", err)
	}

	// 获取账户字段
	totalWalletBalance := 0.0
	totalUnrealizedProfit := 0.0
	availableBalance := 0.0

	if wallet, ok := balance["totalWalletBalance"].(float64); ok {
		totalWalletBalance = wallet
	}
	if unrealized, ok := balance["totalUnrealizedProfit"].(float64); ok {
		totalUnrealizedProfit = unrealized
	}
	if avail, ok := balance["availableBalance"].(float64); ok {
		availableBalance = avail
	}

	// Total Equity = 钱包余额 + 未实现盈亏
	totalEquity := totalWalletBalance + totalUnrealizedProfit

	// 获取持仓计算总保证金
	positions, err := at.trader.GetPositions()
	if err != nil {
		return nil, fmt.Errorf("获取持仓失败: %w", err)
	}

	totalMarginUsed := 0.0
	totalUnrealizedPnL := 0.0
	for _, pos := range positions {
		markPrice, ok := pos["markPrice"].(float64)
		if !ok {
			continue // 跳过无效的持仓
		}
		quantity, ok := pos["positionAmt"].(float64)
		if !ok {
			continue
		}
		if quantity < 0 {
			quantity = -quantity
		}
		unrealizedPnl, ok := pos["unRealizedProfit"].(float64)
		if !ok {
			unrealizedPnl = 0.0
		}
		totalUnrealizedPnL += unrealizedPnl

		leverage := 10
		if lev, ok := pos["leverage"].(float64); ok {
			leverage = int(lev)
		}
		if leverage == 0 {
			leverage = 10 // 避免除零
		}
		marginUsed := (quantity * markPrice) / float64(leverage)
		totalMarginUsed += marginUsed
	}

	totalPnL := totalEquity - at.initialBalance
	totalPnLPct := 0.0
	if at.initialBalance > 0 {
		totalPnLPct = (totalPnL / at.initialBalance) * 100
	}

	marginUsedPct := 0.0
	if totalEquity > 0 {
		marginUsedPct = (totalMarginUsed / totalEquity) * 100
	}

	return map[string]interface{}{
		// 核心字段
		"total_equity":      totalEquity,           // 账户净值 = wallet + unrealized
		"wallet_balance":    totalWalletBalance,    // 钱包余额（不含未实现盈亏）
		"unrealized_profit": totalUnrealizedProfit, // 未实现盈亏（从API）
		"available_balance": availableBalance,      // 可用余额

		// 盈亏统计
		"total_pnl":            totalPnL,           // 总盈亏 = equity - initial
		"total_pnl_pct":        totalPnLPct,        // 总盈亏百分比
		"total_unrealized_pnl": totalUnrealizedPnL, // 未实现盈亏（从持仓计算）
		"initial_balance":      at.initialBalance,  // 初始余额
		"daily_pnl":            at.dailyPnL,        // 日盈亏

		// 持仓信息
		"position_count":  len(positions),  // 持仓数量
		"margin_used":     totalMarginUsed, // 保证金占用
		"margin_used_pct": marginUsedPct,   // 保证金使用率
	}, nil
}

// GetPositions 获取持仓列表（用于API）
func (at *AutoTrader) GetPositions() ([]map[string]interface{}, error) {
	positions, err := at.trader.GetPositions()
	if err != nil {
		return nil, fmt.Errorf("获取持仓失败: %w", err)
	}

	var result []map[string]interface{}
	for _, pos := range positions {
		symbol, ok := pos["symbol"].(string)
		if !ok || symbol == "" {
			continue // 跳过无效的持仓
		}
		side, ok := pos["side"].(string)
		if !ok || side == "" {
			continue
		}
		entryPrice, ok := pos["entryPrice"].(float64)
		if !ok {
			continue
		}
		markPrice, ok := pos["markPrice"].(float64)
		if !ok {
			continue
		}
		quantity, ok := pos["positionAmt"].(float64)
		if !ok {
			continue
		}
		if quantity < 0 {
			quantity = -quantity
		}
		unrealizedPnl, ok := pos["unRealizedProfit"].(float64)
		if !ok {
			unrealizedPnl = 0.0
		}
		liquidationPrice, ok := pos["liquidationPrice"].(float64)
		if !ok {
			liquidationPrice = 0.0
		}

		leverage := 10
		if lev, ok := pos["leverage"].(float64); ok {
			leverage = int(lev)
		}
		if leverage == 0 {
			leverage = 10 // 避免除零
		}

		pnlPct := 0.0
		if side == "long" {
			pnlPct = ((markPrice - entryPrice) / entryPrice) * 100
		} else {
			pnlPct = ((entryPrice - markPrice) / entryPrice) * 100
		}

		marginUsed := (quantity * markPrice) / float64(leverage)

		result = append(result, map[string]interface{}{
			"symbol":             symbol,
			"side":               side,
			"entry_price":        entryPrice,
			"mark_price":         markPrice,
			"quantity":           quantity,
			"leverage":           leverage,
			"unrealized_pnl":     unrealizedPnl,
			"unrealized_pnl_pct": pnlPct,
			"liquidation_price":  liquidationPrice,
			"margin_used":        marginUsed,
		})
	}

	return result, nil
}

// sortDecisionsByPriority 对决策排序：先平仓，再开仓，最后hold/wait
// 这样可以避免换仓时仓位叠加超限
func sortDecisionsByPriority(decisions []decision.Decision) []decision.Decision {
	if len(decisions) <= 1 {
		return decisions
	}

	// 定义优先级
	getActionPriority := func(action string) int {
		switch action {
		case "close_long", "close_short":
			return 1 // 最高优先级：先平仓
		case "open_long", "open_short":
			return 2 // 次优先级：后开仓
		case "hold", "wait":
			return 3 // 最低优先级：观望
		default:
			return 999 // 未知动作放最后
		}
	}

	// 复制决策列表
	sorted := make([]decision.Decision, len(decisions))
	copy(sorted, decisions)

	// 按优先级排序
	for i := 0; i < len(sorted)-1; i++ {
		for j := i + 1; j < len(sorted); j++ {
			if getActionPriority(sorted[i].Action) > getActionPriority(sorted[j].Action) {
				sorted[i], sorted[j] = sorted[j], sorted[i]
			}
		}
	}

	return sorted
}

// printPositionTable 输出美观的持仓信息表格
func printPositionTable(positions []decision.PositionInfo, availableBalance float64) {
	if len(positions) == 0 {
		return
	}

	// 计算账号总价值（可用余额 + 所有持仓的保证金 + 未实现盈亏）
	totalEquity := availableBalance
	for _, pos := range positions {
		totalEquity += pos.MarginUsed + pos.UnrealizedPnL
	}

	log.Println("\n📊 持仓详情:")
	log.Printf("💎 账号总价值: %.2f USDT", totalEquity)
	log.Printf("💰 可用余额: %.2f USDT\n", availableBalance)
	log.Println("┌──────────────┬──────┬─────────────────┬──────────────┬──────────┬──────────────┬──────────────┐")
	log.Println("│ 持仓         │ 杠杆 │ 收益            │ 保证金       │ 保证金率 │ 开仓价格     │ 强平价格     │")
	log.Println("├──────────────┼──────┼─────────────────┼──────────────┼──────────┼──────────────┼──────────────┤")

	for _, pos := range positions {
		// 计算仓位价值
		positionValue := pos.Quantity * pos.MarkPrice

		// 计算保证金率 = (保证金 + 未实现盈亏) / 仓位价值 × 100%
		// 这个指标反映了真实的风险状况,考虑了盈亏影响
		marginRatio := 0.0
		if positionValue > 0 {
			marginRatio = ((pos.MarginUsed + pos.UnrealizedPnL) / positionValue) * 100
		}

		// 格式化收益显示 (金额 + 百分比)
		pnlSign := ""
		if pos.UnrealizedPnL > 0 {
			pnlSign = "+"
		}
		profitStr := fmt.Sprintf("%s%.2f (%s%.1f%%)", pnlSign, pos.UnrealizedPnL, pnlSign, pos.UnrealizedPnLPct)

		// 格式化持仓方向 + 盈亏状态
		// 方向：⬆️ 看多（多单）、⬇️ 看空（空单）
		// 盈亏：📈 赚钱、📉 亏钱、🤷 横盘（盈亏在±1%之间）
		directionEmoji := "⬆️"
		if pos.Side == "short" {
			directionEmoji = "⬇️"
		}

		pnlEmoji := "🤷"
		if pos.UnrealizedPnLPct > 1 {
			pnlEmoji = "📈"
		} else if pos.UnrealizedPnLPct < -1 {
			pnlEmoji = "📉"
		}

		sideText := directionEmoji + pnlEmoji

		// 截断过长的币对名称（保留最多6个字符,超出用..表示）
		displaySymbol := pos.Symbol
		if len(pos.Symbol) > 6 {
			displaySymbol = pos.Symbol[:6] + ".."
		}

		// 格式化价格显示（根据价格大小决定精度）
		var entryPriceStr, liqPriceStr string
		if pos.EntryPrice < 0.01 {
			entryPriceStr = fmt.Sprintf("%.8f", pos.EntryPrice)
			liqPriceStr = fmt.Sprintf("%.8f", pos.LiquidationPrice)
		} else if pos.EntryPrice < 1 {
			entryPriceStr = fmt.Sprintf("%.6f", pos.EntryPrice)
			liqPriceStr = fmt.Sprintf("%.6f", pos.LiquidationPrice)
		} else {
			entryPriceStr = fmt.Sprintf("%.4f", pos.EntryPrice)
			liqPriceStr = fmt.Sprintf("%.4f", pos.LiquidationPrice)
		}

		// 截断过长的价格字符串（固定最大长度）
		if len(entryPriceStr) > 12 {
			entryPriceStr = entryPriceStr[:12]
		}
		if len(liqPriceStr) > 12 {
			liqPriceStr = liqPriceStr[:12]
		}

		// 截断过长的收益字符串（固定最大长度）
		if len(profitStr) > 15 {
			profitStr = profitStr[:15]
		}

		// 输出表格行（使用固定宽度格式）
		log.Printf("│ %s %-6s │ %3dx │ %-15s │ %8.2f USDT │ %6.2f%% │ %12s │ %12s │",
			sideText,
			displaySymbol,
			pos.Leverage,
			profitStr,
			pos.MarginUsed,
			marginRatio,
			entryPriceStr,
			liqPriceStr,
		)
	}

	log.Println("└──────────────┴──────┴─────────────────┴──────────────┴──────────┴──────────────┴──────────────┘")
}
