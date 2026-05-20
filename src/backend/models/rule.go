package models

import (
	"sync"

	"magitrickle/utils/intID"

	"github.com/IGLOU-EU/go-wildcard/v2"
	"github.com/dlclark/regexp2"
)

const (
	RuleTypeDomain    string = "domain"
	RuleTypeNamespace string = "namespace"
	RuleTypeWildcard  string = "wildcard"
	RuleTypeRegEx     string = "regex"
	RuleTypeSubnet    string = "subnet"
	RuleTypeSubnet6   string = "subnet6"
)

type Rule struct {
	ID     intID.ID `yaml:"id"`
	Name   string   `yaml:"name"`
	Type   string   `yaml:"type"`
	Rule   string   `yaml:"rule"`
	Enable bool     `yaml:"enable"`

	compileOnce sync.Once
	compileWait sync.WaitGroup
	compileErr  error
	compiled    func(string) bool
}

type RuntimeRule interface {
	IsEnabled() bool
	RuleType() string
	RuleValue() string
	IsMatch(string) bool
}

func (d *Rule) IsEnabled() bool {
	return d.Enable
}

func (d *Rule) RuleType() string {
	return d.Type
}

func (d *Rule) RuleValue() string {
	return d.Rule
}

func (d *Rule) Compile() error {
	d.compileOnce.Do(func() {
		d.compileWait.Add(1)
		defer d.compileWait.Done()

		switch d.Type {
		case RuleTypeRegEx:
			re, err := regexp2.Compile(d.Rule, regexp2.IgnoreCase)
			if err != nil {
				d.compileErr = err
				d.compiled = func(string) bool { return false }
				return
			}
			d.compiled = func(s string) bool {
				ok, _ := re.MatchString(s)
				return ok
			}
		}
	})
	d.compileWait.Wait()
	return d.compileErr
}

func (d *Rule) IsMatch(domainName string) bool {
	return matchRule(d.Type, d.Rule, domainName, func(s string) bool {
		err := d.Compile()
		if err != nil {
			return false
		}
		return d.compiled(s)
	})
}

func (d *SubscriptionRule) IsEnabled() bool {
	return d.Enable
}

func (d *SubscriptionRule) RuleType() string {
	return d.Type
}

func (d *SubscriptionRule) RuleValue() string {
	return d.Rule
}

func (d *SubscriptionRule) Compile() error {
	d.compileOnce.Do(func() {
		d.compileWait.Add(1)
		defer d.compileWait.Done()

		switch d.Type {
		case RuleTypeRegEx:
			re, err := regexp2.Compile(d.Rule, regexp2.IgnoreCase)
			if err != nil {
				d.compileErr = err
				d.compiled = func(string) bool { return false }
				return
			}
			d.compiled = func(s string) bool {
				ok, _ := re.MatchString(s)
				return ok
			}
		}
	})
	d.compileWait.Wait()
	return d.compileErr
}

func (d *SubscriptionRule) IsMatch(domainName string) bool {
	return matchRule(d.Type, d.Rule, domainName, func(s string) bool {
		err := d.Compile()
		if err != nil {
			return false
		}
		return d.compiled(s)
	})
}

func matchRule(ruleType, rule string, domainName string, matchRegex func(string) bool) bool {
	switch ruleType {
	case RuleTypeDomain:
		return domainName == rule

	case RuleTypeNamespace:
		if domainName == rule {
			return true
		}

		ruleLen := len(rule)
		domainLen := len(domainName)
		if domainLen < ruleLen+1 {
			return false
		}
		return domainName[domainLen-ruleLen-1] == '.' && domainName[domainLen-ruleLen:] == rule

	case RuleTypeWildcard:
		return wildcard.Match(rule, domainName)

	case RuleTypeRegEx:
		return matchRegex(domainName)

	case RuleTypeSubnet, RuleTypeSubnet6:
		return false
	}
	return false
}
